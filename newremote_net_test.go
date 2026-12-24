//go:build tadenet

package main

import "testing"

func TestCanSendOwned(t *testing.T) {
	if !canSend(Pane{Ext: true, Owned: true}, false) || canSend(Pane{Ext: true}, false) {
		t.Fatal("canSend")
	}
}
