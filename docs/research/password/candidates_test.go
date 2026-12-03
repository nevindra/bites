package candidates

import (
	"testing"

	"golang.org/x/crypto/argon2"
)

func bench(b *testing.B, m, t uint32, p uint8) {
	salt := make([]byte, 16)
	b.ReportAllocs()
	for range b.N {
		argon2.IDKey([]byte("correct horse battery"), salt, t, m, p, 32)
	}
}

func BenchmarkOWASPMinimum_19MiB_t2_p1(b *testing.B)  { bench(b, 19*1024, 2, 1) }
func BenchmarkOWASP_46MiB_t1_p1(b *testing.B)         { bench(b, 47104, 1, 1) }
func BenchmarkMemory32MiB_t3_p1(b *testing.B)         { bench(b, 32*1024, 3, 1) }
func BenchmarkChosen_64MiB_t3_p1(b *testing.B)        { bench(b, 64*1024, 3, 1) }
func BenchmarkRFC9106Second_64MiB_t3_p4(b *testing.B) { bench(b, 64*1024, 3, 4) }
