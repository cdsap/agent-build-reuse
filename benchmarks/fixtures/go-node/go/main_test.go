package main

import "testing"

func TestValue(t *testing.T) {
	if value() <= 0 {
		t.Fatal("expected positive value")
	}
}
