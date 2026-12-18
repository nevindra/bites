package engine

import (
	"fmt"
	"testing"
)

func TestStatusTextNamesTheStatusesTheFrameworkAnswersWith(t *testing.T) {
	for code, want := range map[int]string{200: "OK", 303: "See Other", 404: "Not Found", 405: "Method Not Allowed", 599: "Status 599"} {
		if got := StatusText(code); got != want {
			t.Errorf("StatusText(%d) = %q, want %q", code, got, want)
		}
	}
}

func TestAppendStatusLineMatchesStatusTextForEveryThreeDigitCode(t *testing.T) {
	for code := 100; code <= 599; code++ {
		want := fmt.Sprintf("HTTP/1.1 %d %s\r\n", code, StatusText(code))
		if got := string(appendStatusLine(nil, code)); got != want {
			t.Fatalf("appendStatusLine(%d) = %q, want %q", code, got, want)
		}
	}
}
