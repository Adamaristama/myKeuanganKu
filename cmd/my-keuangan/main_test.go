package main

import (
	"bytes"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestHashPasswordFromReader(t *testing.T) {
	var out bytes.Buffer
	if err := hashPasswordFromReader(strings.NewReader("sandi-dummy-f5\r\n"), &out); err != nil {
		t.Fatalf("hashPasswordFromReader gagal: %v", err)
	}
	hash := strings.TrimSpace(out.String())
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte("sandi-dummy-f5")); err != nil {
		t.Fatalf("hash hasil tidak cocok dengan kata sandi uji: %v", err)
	}
	cost, err := bcrypt.Cost([]byte(hash))
	if err != nil || cost < bcrypt.DefaultCost {
		t.Fatalf("cost bcrypt harus >= %d, dapat %d", bcrypt.DefaultCost, cost)
	}

	out.Reset()
	if err := hashPasswordFromReader(strings.NewReader(""), &out); err == nil {
		t.Error("input kosong seharusnya ditolak")
	}

	out.Reset()
	if err := hashPasswordFromReader(strings.NewReader(strings.Repeat("a", 73)), &out); err == nil {
		t.Error("kata sandi > 72 byte seharusnya ditolak")
	}
}
