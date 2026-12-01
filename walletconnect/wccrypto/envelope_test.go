package wccrypto

import (
	"bytes"
	"testing"
)

func TestEncryptDecryptRoundTrip(t *testing.T) {
	var k [32]byte
	for i := range k {
		k[i] = byte(i)
	}
	msg := []byte(`{"hello":"world"}`)
	env, err := Encrypt(k, msg)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	out, err := Decrypt(k, env)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	if out.Type != 0 {
		t.Errorf("type = %d, want 0", out.Type)
	}
	if !bytes.Equal(out.Plaintext, msg) {
		t.Errorf("plaintext mismatch: got %q want %q", out.Plaintext, msg)
	}
}
