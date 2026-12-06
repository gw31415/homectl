package homekit

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReadMacState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mac.json")
	now := time.Now()
	if st := readMacState(path, now); st.Mac != "offline" {
		t.Errorf("無いときは offline: %+v", st)
	}
	os.WriteFile(path, []byte(`{"mac":"screen-off","ready":true,"usb":"configured","screen":"off"}`+"\n"), 0o644)
	if st := readMacState(path, now); st.Mac != "screen-off" || macScreenOn(st) {
		t.Errorf("screen-off: %+v", st)
	}
	os.WriteFile(path, []byte(`{"mac":"awake"}`), 0o644)
	if st := readMacState(path, now); !macScreenOn(st) {
		t.Errorf("awake は画面がついているとみなす: %+v", st)
	}
	if st := readMacState(path, now.Add(2*time.Minute)); st.Mac != "offline" {
		t.Errorf("古いときは offline: %+v", st)
	}
	os.WriteFile(path, []byte(`{`), 0o644)
	if st := readMacState(path, now); st.Mac != "offline" {
		t.Errorf("壊れているときは offline: %+v", st)
	}
}
