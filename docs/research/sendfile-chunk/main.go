// Command sendfile-chunk measures the throughput of a File sent with sendfile(2) over loopback:
// "server <file>" serves it, "client <addr> <pid>" downloads it on keep-alive connections for a
// while and prints the rate and the server's CPU time for each GiB. See README.md.
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nevindra/bites"
)

func main() {
	conns := flag.Int("c", 1, "connections")
	dur := flag.Duration("d", 5*time.Second, "time to measure")
	flag.Parse()
	var err error
	switch flag.Arg(0) {
	case "server":
		err = server(flag.Arg(1))
	case "client":
		err = client(flag.Arg(1), flag.Arg(2), *conns, *dur)
	default:
		err = fmt.Errorf("give server <file> or client <addr> <server pid>")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func server(file string) error {
	root, err := os.OpenRoot(filepath.Dir(file))
	if err != nil {
		return err
	}
	app := bites.New(bites.Options{})
	app.Public().Get("/f", func(context.Context, struct{}) (bites.File, error) {
		return bites.FileRoot(root, filepath.Base(file)), nil
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	fmt.Println(ln.Addr())
	return app.Serve(context.Background(), ln)
}

// cpu is the user and system time of the process pid, from /proc (100 ticks a second).
func cpu(pid string) (time.Duration, error) {
	b, err := os.ReadFile("/proc/" + pid + "/stat")
	if err != nil {
		return 0, err
	}
	f := strings.Fields(string(b)[strings.LastIndexByte(string(b), ')')+2:])
	u, _ := strconv.ParseInt(f[11], 10, 64)
	s, _ := strconv.ParseInt(f[12], 10, 64)
	return time.Duration(u+s) * 10 * time.Millisecond, nil
}

func client(addr, pid string, conns int, dur time.Duration) error {
	var total atomic.Int64
	var wg sync.WaitGroup
	before, err := cpu(pid)
	if err != nil {
		return err
	}
	start := time.Now()
	for range conns {
		wg.Go(func() {
			nc, err := net.Dial("tcp", addr)
			if err != nil {
				panic(err)
			}
			defer nc.Close()
			br := bufio.NewReaderSize(nc, 256<<10)
			buf := make([]byte, 256<<10)
			for time.Since(start) < dur {
				if _, err := io.WriteString(nc, "GET /f HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
					panic(err)
				}
				res, err := http.ReadResponse(br, nil)
				if err != nil {
					panic(err)
				}
				for {
					n, err := res.Body.Read(buf)
					total.Add(int64(n))
					if err == io.EOF {
						break
					}
					if err != nil {
						panic(err)
					}
				}
			}
		})
	}
	wg.Wait()
	took := time.Since(start)
	after, err := cpu(pid)
	if err != nil {
		return err
	}
	gib := float64(total.Load()) / (1 << 30)
	fmt.Printf("%.2f GiB/s  %.0f ms server CPU/GiB\n", gib/took.Seconds(), float64((after-before).Milliseconds())/gib)
	return nil
}
