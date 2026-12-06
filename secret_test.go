package bites_test

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/nevindra/bites"
)

func TestAKeyIsReadFromSixtyFourHexCharactersOrFromBase64OfThirtyTwoBytes(t *testing.T) {
	raw := bytes.Repeat([]byte{0xab}, 32)
	want := keyOf(0xab)
	for name, text := range map[string]string{
		"hex":               hex.EncodeToString(raw),
		"upper case hex":    strings.ToUpper(hex.EncodeToString(raw)),
		"base64":            base64.StdEncoding.EncodeToString(raw),
		"base64 unpadded":   base64.RawStdEncoding.EncodeToString(raw),
		"base64 url":        base64.URLEncoding.EncodeToString(raw),
		"base64 url no pad": base64.RawURLEncoding.EncodeToString(raw),
	} {
		got, err := bites.ParseKey(text)
		if err != nil || got != want {
			t.Errorf("%s: ParseKey = %v, %v", name, got == want, err)
		}
		var k bites.Key
		if err := k.UnmarshalText([]byte(text)); err != nil || k != want {
			t.Errorf("%s: UnmarshalText = %v, %v", name, k == want, err)
		}
	}
}

func TestAKeyOfTheWrongLengthOrOfZerosOrOfNothingIsRefusedWithAnErrorThatNeverHoldsTheText(t *testing.T) {
	for name, c := range map[string]struct{ text, want string }{
		"empty":              {"", "the key is empty"},
		"sixteen bytes":      {base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 16)), "decodes to 16 bytes"},
		"forty bytes":        {base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 40)), "decodes to 40 bytes"},
		"zeros":              {strings.Repeat("00", 32), "all zeros"},
		"not hex or base64":  {"this is not a key!!", "not 64 hexadecimal characters or base64"},
		"sixty four non hex": {strings.Repeat("zz", 32), "decodes to"},
	} {
		_, err := bites.ParseKey(c.text)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error holding %q", name, err, c.want)
			continue
		}
		if c.text != "" && strings.Contains(err.Error(), c.text) {
			t.Errorf("%s: the error holds the text: %v", name, err)
		}
	}
}

func TestASecretIsNotWrittenByAnEncoderALoggerOrAFormatterAndCanBeReadWithReveal(t *testing.T) {
	type settings struct {
		Token bites.Secret
		Key   bites.Key
		Name  string
	}
	st := settings{Token: bites.NewSecret("hunter2"), Key: keyOf(3), Name: "orders"}
	j, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(j), "hunter2") || !strings.Contains(string(j), `"Token":"[secret]"`) {
		t.Errorf("JSON: %s", j)
	}
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	log.Info("settings", "token", st.Token, "key", st.Key, "all", st)
	if strings.Contains(buf.String(), "hunter2") || strings.Contains(buf.String(), "\x03") || !strings.Contains(buf.String(), "[secret]") || !strings.Contains(buf.String(), "[key]") {
		t.Errorf("slog: %s", buf.String())
	}
	if got, _ := st.Token.MarshalText(); string(got) != "[secret]" {
		t.Errorf("MarshalText = %q", got)
	}
	var back bites.Secret
	if err := back.UnmarshalText([]byte("from the environment")); err != nil || back.Reveal() != "from the environment" {
		t.Errorf("UnmarshalText: %v %q", err, back.Reveal())
	}
	if (bites.Secret{}).Reveal() != "" {
		t.Error("the zero Secret is not empty")
	}
}

func TestAKeyIsNotWrittenByAnEncoderAsItsBytes(t *testing.T) {
	type settings struct{ Key bites.Key }
	j, err := json.Marshal(settings{Key: keyOf(3)})
	if err != nil {
		t.Fatal(err)
	}
	if string(j) != `{"Key":"[key]"}` {
		t.Errorf("JSON: %s", j)
	}
	if got, _ := keyOf(3).MarshalText(); string(got) != "[key]" {
		t.Errorf("MarshalText = %q", got)
	}
	if got, _ := json.Marshal(map[bites.Key]int{keyOf(3): 1}); strings.Contains(string(got), "\x03") || !strings.Contains(string(got), "[key]") {
		t.Errorf("a Key as a map key: %s", got)
	}
}
