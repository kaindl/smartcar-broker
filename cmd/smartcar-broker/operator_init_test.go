//go:build linux

package main

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
)

func TestOperatorInitRejectsNoninteractiveInput(t *testing.T) {
	input, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer writer.Close()

	err = runOperatorInit(context.Background(), "/not-used/operator.sock", input, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "interactive physical local console") {
		t.Fatalf("noninteractive operator init returned %v", err)
	}
}
