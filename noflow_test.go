package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// AC-NOFLOW: the Mac app has no Flow UI; the `tade flow` command stays.
func TestNoFlowInMacApp(t *testing.T) {
	files, err := filepath.Glob("mac/Sources/Tade/*.swift")
	if err != nil || len(files) == 0 {
		t.Fatalf("no Swift sources found: %v", err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, word := range []string{"showFlow", "FlowSheet"} {
			if strings.Contains(string(b), word) {
				t.Errorf("%s still mentions %s", f, word)
			}
		}
	}
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `case "flow":`) {
		t.Error(`main.go no longer dispatches the "flow" command`)
	}
}
