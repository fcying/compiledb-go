//go:build windows

package internal

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteFileAtomicallyPreservesDatabaseWhenReaderBlocksReplacement(t *testing.T) {
	tmpDir := t.TempDir()
	outputFile := filepath.Join(tmpDir, "compile_commands.json")
	original := []byte("old database\n")
	err := os.WriteFile(outputFile, original, 0o600)
	if err != nil {
		t.Fatalf("create original output failed: %v", err)
	}
	reader, err := os.Open(outputFile)
	if err != nil {
		t.Fatalf("open original output reader failed: %v", err)
	}
	newData := []byte("new\n")
	replaceErr := writeFileAtomically(t.Context(), outputFile, newData)
	err = reader.Close()
	if err != nil {
		t.Fatal(err)
	}
	if replaceErr == nil {
		t.Fatal("expected the reader to prevent replacement")
	}
	got, err := os.ReadFile(outputFile)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatalf("blocked replacement damaged database: %q, %v", got, err)
	}
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatalf("read output directory failed: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(outputFile) {
		t.Fatalf("failed replacement left temporary files: %#v", entries)
	}
	err = writeFileAtomically(t.Context(), outputFile, newData)
	if err != nil {
		t.Fatalf("retry after reader closed: %v", err)
	}
	got, err = os.ReadFile(outputFile)
	if err != nil || !bytes.Equal(got, newData) {
		t.Fatalf("retry did not replace database: %q, %v", got, err)
	}
}
