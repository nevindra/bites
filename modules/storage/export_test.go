package storage

import (
	"context"
	"net/url"
	"time"
)

// Signature signs the way the S3 disk does, for the documented example of AWS.
func Signature(access, secret, region, method, path string, q url.Values, host string, d time.Duration, t time.Time) string {
	s := signer{access: access, secret: secret, region: region}
	return s.presign(method, path, q, map[string]string{"host": host}, d, t)
}

// MakeBucket creates the bucket of s and returns a function that empties and removes it.
func (s *S3) MakeBucket(ctx context.Context) (cleanup func(), err error) {
	resp, err := s.send(ctx, call{op: "mkbucket", method: "PUT"})
	if err != nil {
		return nil, err
	}
	resp.Body.Close()
	return func() {
		ctx := context.Background()
		for {
			pg, err := s.List(ctx, ListOptions{})
			if err != nil {
				return
			}
			for _, o := range pg.Objects {
				s.Delete(ctx, o.Key)
			}
			if pg.Next == "" {
				break
			}
		}
		if r, err := s.send(ctx, call{op: "rmbucket", method: "DELETE"}); err == nil {
			r.Body.Close()
		}
	}, nil
}
