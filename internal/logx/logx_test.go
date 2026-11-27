package logx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "logs", "app.log")
	l, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	l.maxSize = 200
	for i := 0; i < 40; i++ {
		l.Printf("line %03d %s", i, strings.Repeat("x", 30))
	}
	l.Close()

	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 3 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("应保留 3 个文件，实际 %v", names)
	}
	for _, e := range entries {
		st, _ := e.Info()
		if st.Size() > 200 {
			t.Errorf("%s 超过上限: %d", e.Name(), st.Size())
		}
	}
	cur, _ := os.ReadFile(path)
	if !strings.Contains(string(cur), "line 039") {
		t.Errorf("最新一行应在当前文件中")
	}
}

func TestNilLoggerIsSafe(t *testing.T) {
	var l *Logger
	l.Printf("x")
	l.Close()
}
