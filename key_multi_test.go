package main

import (
	"reflect"
	"testing"
)

func TestSendKeysArgsBatchesKeys(t *testing.T) {
	got := sendKeysArgs("%3", []string{"a", "Enter", "Enter"})
	want := []string{"send-keys", "-t", "%3", "a", "Enter", "Enter"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestSendKeysArgsRemoteOneCommand(t *testing.T) {
	p := Pane{ID: "%1", Ext: true, Host: "mini"}
	a := sendKeysArgs(p.ID, []string{"Up", "Enter"})
	if len(a) != 5 || a[3] != "Up" || a[4] != "Enter" {
		t.Fatalf("unexpected args %v", a)
	}
	if cmd := p.tmuxCmd(a...); cmd == "" {
		t.Fatal("empty remote command")
	}
}
