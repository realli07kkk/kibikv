package redis

import (
	"bytes"
	"strings"
	"testing"
)

func TestRESP3RoundTrip(t *testing.T) {
	frames := []string{
		"%2\r\n+map\r\n~2\r\n#t\r\n#f\r\n:1\r\n*3\r\n,1.25\r\n_\r\n(1234567890123456789012345\r\n",
		"|1\r\n+ttl\r\n:1\r\n=7\r\ntxt:a\nb\r\n",
		">3\r\n+message\r\n$0\r\n\r\n$2\r\n\x00\xff\r\n",
		"*4\r\n,inf\r\n,-inf\r\n,nan\r\n,1e360\r\n", "!7\r\nERR a\nb\r\n", "%0\r\n", "~0\r\n",
	}
	d := NewDecoder(strings.NewReader(strings.Join(frames, "")))
	for _, frame := range frames {
		budget := 4096
		r, e := d.DecodeRESP3(&budget)
		if e != nil || budget >= 4096 {
			t.Fatal(frame, e)
		}
		b, e := EncodeToBytes(r)
		if e != nil || !bytes.Equal(b, []byte(frame)) {
			t.Fatalf("%q -> %q: %v", frame, b, e)
		}
		if r.Type == TypeBlobError && !r.IsError() {
			t.Fatal("blob error")
		}
	}
}
func TestRESP3RejectMalformed(t *testing.T) {
	for _, frame := range []string{
		"#true\r\n", "_0\r\n", "(2z\r\n", ":xyz\r\n", ",1x\r\n", "=2\r\nab\r\n", "~5\r\n", "%-1\r\n", "%99999999999999999\r\n",
		"!536870912\r\n", "|1\r\n+key\r\n:2\r\n", strings.Repeat("%1\r\n+x\r\n", 35) + "_\r\n", "$-1\r\n", "*-1\r\n",
	} {
		budget := 4096
		d := NewDecoder(strings.NewReader(frame))
		if _, e := d.DecodeRESP3(&budget); e == nil {
			t.Fatal(frame)
		}
		if _, e := d.DecodeRESP3(&budget); e != ErrFailedDecoder {
			t.Fatal(frame, e)
		}
	}
	if _, err := EncodeToBytes(&Resp{Type: TypeMap, Array: []*Resp{NewString([]byte("key"))}}); err == nil {
		t.Fatal("map without value")
	}
}
