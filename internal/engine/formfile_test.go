package engine

import (
	"bufio"
	"bytes"
	"fmt"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestReceiveFileReleasesUnusedOverReservedMemory(t *testing.T) {
	dir := t.TempDir()
	var share atomic.Int64
	f1 := fileBytes(40 << 10)
	f2 := fileBytes(40 << 10)
	var body bytes.Buffer
	body.WriteString("--" + boundary + "\r\nContent-Disposition: form-data; name=\"a\"; filename=\"a.bin\"\r\nContent-Type: application/octet-stream\r\n\r\n")
	body.Write(f1)
	body.WriteString("\r\n--" + boundary + "\r\nContent-Disposition: form-data; name=\"b\"; filename=\"b.bin\"\r\nContent-Type: application/octet-stream\r\n\r\n")
	body.Write(f2)
	body.WriteString("\r\n--" + boundary + "--\r\n")

	errCh := make(chan error, 1)
	_, c := tcpPair(t, true, func(ex *Exchange) {
		m, err := ex.OpenMultipart(UploadOptions{
			Max:        1 << 20,
			Timeout:    5 * time.Second,
			MaxParts:   4,
			Boundary:   []byte(boundary),
			Share:      &share,
			ShareMax:   100 << 10,
			MemRequest: 100 << 10,
			Dir:        dir,
		})
		if err != nil {
			errCh <- err
			ex.Respond(500)
			return
		}
		p1, err := m.Next()
		if err != nil {
			errCh <- err
			ex.Respond(500)
			return
		}
		u1, err := m.ReceiveFile(p1.Gen, 1<<20, nil)
		if err != nil {
			errCh <- err
			ex.Respond(500)
			return
		}
		if u1.f != nil {
			errCh <- fmt.Errorf("file 1 spilled to disk unexpectedly")
			ex.Respond(500)
			return
		}
		if got := share.Load(); got != int64(len(f1)) {
			errCh <- fmt.Errorf("after file 1: share = %d, want exact %d (excess over-reservation not released)", got, len(f1))
			ex.Respond(500)
			return
		}
		p2, err := m.Next()
		if err != nil {
			errCh <- err
			ex.Respond(500)
			return
		}
		u2, err := m.ReceiveFile(p2.Gen, 1<<20, nil)
		if err != nil {
			errCh <- err
			ex.Respond(500)
			return
		}
		if u2.f != nil {
			errCh <- fmt.Errorf("file 2 spilled to disk even though total 80 KiB fits in 100 KiB MemRequest")
			ex.Respond(500)
			return
		}
		if got := share.Load(); got != int64(len(f1)+len(f2)) {
			errCh <- fmt.Errorf("after file 2: share = %d, want exact %d", got, len(f1)+len(f2))
			ex.Respond(500)
			return
		}
		errCh <- nil
		ex.Respond(200)
	})
	head := "POST /u HTTP/1.1\r\nHost: x\r\nContent-Type: multipart/form-data; boundary=" + boundary + "\r\nContent-Length: " + strconv.Itoa(body.Len()) + "\r\n\r\n"
	c.Write([]byte(head))
	c.Write(body.Bytes())
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	status, _ := readReply(t, bufio.NewReader(c))
	if err := <-errCh; err != nil {
		t.Fatal(err)
	}
	if status != 200 {
		t.Fatalf("status = %d, want 200", status)
	}
	if got := share.Load(); got != 0 {
		t.Fatalf("after request finished: share = %d, want 0", got)
	}
}

func TestReceiveFileHoldsReservationUntilSpillFinishes(t *testing.T) {
	dir := t.TempDir()
	var share atomic.Int64
	firstHalf := fileBytes(64 << 10)
	secondHalf := fileBytes(36 << 10)

	partHead := "--" + boundary + "\r\nContent-Disposition: form-data; name=\"a\"; filename=\"a.bin\"\r\nContent-Type: application/octet-stream\r\n\r\n"
	partTail := "\r\n--" + boundary + "--\r\n"

	inHandler := make(chan struct{})
	errCh := make(chan error, 1)
	_, c := tcpPair(t, true, func(ex *Exchange) {
		m, err := ex.OpenMultipart(UploadOptions{
			Max:        1 << 20,
			Timeout:    5 * time.Second,
			MaxParts:   4,
			Boundary:   []byte(boundary),
			Share:      &share,
			ShareMax:   64 << 10,
			MemRequest: 64 << 10,
			Dir:        dir,
		})
		if err != nil {
			errCh <- err
			ex.Respond(500)
			return
		}
		p, err := m.Next()
		if err != nil {
			errCh <- err
			ex.Respond(500)
			return
		}
		close(inHandler)
		u, err := m.ReceiveFile(p.Gen, 1<<20, nil)
		if err != nil {
			errCh <- err
			ex.Respond(500)
			return
		}
		if u.f == nil {
			errCh <- fmt.Errorf("expected file to spill to disk")
			ex.Respond(500)
			return
		}
		if got := share.Load(); got != 0 {
			errCh <- fmt.Errorf("after spill finished: share = %d, want 0", got)
			ex.Respond(500)
			return
		}
		errCh <- nil
		ex.Respond(200)
	})

	// Send chunked request: first chunk fills the 64 KiB buffer so ReceiveFile enters m.spill and
	// blocks waiting for the second chunk.
	head := "POST /u HTTP/1.1\r\nHost: x\r\nContent-Type: multipart/form-data; boundary=" + boundary + "\r\nTransfer-Encoding: chunked\r\n\r\n"
	c.Write([]byte(head))
	chunk1 := append([]byte(partHead), firstHalf...)
	fmt.Fprintf(c, "%x\r\n", len(chunk1))
	c.Write(chunk1)
	c.Write([]byte("\r\n"))

	<-inHandler
	// Give ReceiveFile time to read all 64 KiB, hit len==cap, enter m.spill, write buf, and block on chunk2.
	time.Sleep(50 * time.Millisecond)
	if got := share.Load(); got != 64<<10 {
		t.Errorf("while spill is still running: share = %d, want %d (must not release before spill finishes)", got, 64<<10)
	}

	chunk2 := append(secondHalf, []byte(partTail)...)
	fmt.Fprintf(c, "%x\r\n", len(chunk2))
	c.Write(chunk2)
	c.Write([]byte("\r\n0\r\n\r\n"))

	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	status, _ := readReply(t, bufio.NewReader(c))
	if err := <-errCh; err != nil {
		t.Fatal(err)
	}
	if status != 200 {
		t.Fatalf("status = %d, want 200", status)
	}
}
