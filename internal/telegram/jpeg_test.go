package telegram

import (
	"bytes"
	"os"
	"testing"
)

func TestToJPEGFromWebP(t *testing.T) {
	data, err := os.ReadFile("testdata/photo.webp")
	if err != nil {
		t.Fatal(err)
	}
	jpg, err := toJPEG(data)
	if err != nil {
		t.Fatalf("toJPEG: %v", err)
	}
	if len(jpg) == 0 {
		t.Fatal("empty jpeg")
	}
	if !isJPEG(jpg) {
		t.Fatalf("not a jpeg: %x %x %x", jpg[0], jpg[1], jpg[2])
	}
}

func TestToJPEGPassthrough(t *testing.T) {
	raw := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F'}
	got, err := toJPEG(raw)
	if err != nil {
		t.Fatalf("toJPEG passthrough: %v", err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("expected JPEG bytes unchanged")
	}
}

func TestToJPEGInvalid(t *testing.T) {
	if _, err := toJPEG([]byte("not a webp")); err == nil {
		t.Fatal("expected error for invalid input")
	}
}

func TestValidateImageDimensions(t *testing.T) {
	if err := validateImageDimensions(1920, 1080); err != nil {
		t.Errorf("valid image rejected: %v", err)
	}
	if err := validateImageDimensions(0, 100); err == nil {
		t.Error("zero width should fail")
	}
	if err := validateImageDimensions(5000, 5000); err == nil {
		t.Error("25M pixels should fail")
	}
	if err := validateImageDimensions(6000, 5000); err == nil {
		t.Error("width+height > 10000 should fail")
	}
	if err := validateImageDimensions(2100, 100); err == nil {
		t.Error("aspect ratio > 20 should fail")
	}
}
