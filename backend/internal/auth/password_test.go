package auth

import (
	"strings"
	"testing"
)

func TestHashAndVerify(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("unexpected format %s", h)
	}
	ok, err := VerifyPassword(h, "correct horse battery")
	if err != nil || !ok {
		t.Fatal("valid password rejected")
	}
	ok, _ = VerifyPassword(h, "wrong horse battery")
	if ok {
		t.Fatal("wrong password accepted")
	}
	h2, _ := HashPassword("correct horse battery")
	if h == h2 {
		t.Fatal("salt not random")
	}
}

func TestRejectsMalformedAndAbusiveHashes(t *testing.T) {
	for _, h := range []string{"", "$2a$10$abc", "$argon2id$v=19$m=999999999,t=2,p=1$c2FsdA$aGFzaA"} {
		if _, err := VerifyPassword(h, "x"); err == nil {
			t.Errorf("expected error for %q", h)
		}
	}
}

func TestPasswordLength(t *testing.T) {
	if _, err := HashPassword("short"); err == nil {
		t.Fatal("short password accepted")
	}
}

func TestTokens(t *testing.T) {
	raw, hash, err := NewToken()
	if err != nil || len(raw) < 40 || len(hash) != 32 {
		t.Fatal("bad token")
	}
	if string(HashToken(raw)) != string(hash) {
		t.Fatal("hash mismatch")
	}
	if !ConstantTimeEqual("abc", "abc") || ConstantTimeEqual("abc", "abd") {
		t.Fatal("compare")
	}
}
