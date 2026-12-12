package localstate

import (
	"os"
	"testing"
)

func TestLocalState(t *testing.T) {
	d := t.TempDir()
	f, err := Open(d, "a", "state.json", 12)
	if err != nil {
		t.Fatal(err)
	}
	g, err := Open(d, "b", "state.json", 12)
	if err != nil {
		t.Fatal(err)
	}
	var x string
	if err = f.Write("v1"); err != nil {
		t.Fatal(err)
	}
	if err = f.Write("too many bytes"); err == nil {
		t.Fatal("accepted oversize")
	}
	if ok, err := f.Read(&x); !ok || err != nil || x != "v1" {
		t.Fatal(x, err)
	}
	if ok, err := g.Read(&x); ok || err != nil {
		t.Fatal("product collision", err)
	}
	if st, e := os.Stat(f.path); e != nil || st.Mode().Perm()&0077 != 0 {
		t.Fatal(e)
	}
	if err = os.WriteFile(f.path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = f.Read(&x); err == nil {
		t.Fatal("ignored corruption")
	}
}
