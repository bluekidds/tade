package main

// The Mac UI test (mac/uitest) runs the app as a test instance. The Mac sources are checked as text, since
// there is no Swift compiler here.

import (
	"os"
	"strings"
	"testing"
)

func TestUITestInstance(t *testing.T) {
	b, err := os.ReadFile("mac/Sources/Tade/Engine.swift")
	if err != nil {
		t.Fatal("no Mac sources here")
	}
	for _, want := range []string{
		`if AppDefaults.isolated, let p = ProcessInfo.processInfo.environment["TADE_BIN"]`,
		`(AppDefaults.isolated ? own + extra : extra + own)`,
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("Engine.swift lacks %s", want)
		}
	}
}
