package main

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
)

func TestLambdaCodeEdit(t *testing.T) {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, body := range map[string]string{"src/app.py": "a\nb\nc\n", "lib.so": "binary"} {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(body))
	}
	w.Close()

	for _, handler := range []string{"src/app.handler", "src.app.handler"} {
		if got, err := handlerFile([]string{"lib.so", "src/app.py"}, handler); err != nil || got != "src/app.py" {
			t.Fatal(handler, got, err)
		}
	}
	if _, err := handlerFile([]string{"bootstrap"}, "bootstrap"); err == nil {
		t.Fatal("compiled binary offered for editing")
	}

	out, err := replaceEntry(buf.Bytes(), "src/app.py", "a\nB\nc\n")
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"src/app.py": "a\nB\nc\n", "lib.so": "binary"} {
		if got, err := readEntry(out, name); err != nil || got != want {
			t.Fatal(name, got, err)
		}
	}
	if _, err := replaceEntry(buf.Bytes(), "gone.py", ""); err == nil {
		t.Fatal("missing file accepted")
	}

	d, err := lineDiff("a\nb\nc\n", "a\nB\nc")
	if err != nil || !strings.Contains(d, "line 2") || !strings.Contains(d, "- b\n+ B\n") {
		t.Fatal(d, err)
	}
	if _, err := lineDiff("a\n", "a"); err == nil {
		t.Fatal("trailing newline counted as a change")
	}
}
