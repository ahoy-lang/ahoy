package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func generateLockSigningKey(dir, baseName string) (string, string, error) {
	if baseName == "" {
		baseName = "ahoy-signing"
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", "", err
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return "", "", err
	}
	privPath := filepath.Join(dir, baseName+".key")
	pubPath := filepath.Join(dir, baseName+".pub")
	if err := os.WriteFile(privPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0600); err != nil {
		return "", "", err
	}
	pubDER, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "", "", err
	}
	if err := os.WriteFile(pubPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}), 0644); err != nil {
		return "", "", err
	}
	return privPath, pubPath, nil
}

func loadEd25519PrivateKey(spec string) (ed25519.PrivateKey, error) {
	data, err := os.ReadFile(spec)
	if err != nil {
		return nil, fmt.Errorf("read signing key %s: %w", spec, err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("signing key %s is not PEM-encoded", spec)
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse signing key %s: %w", spec, err)
	}
	priv, ok := key.(ed25519.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("signing key %s is not Ed25519", spec)
	}
	return priv, nil
}

// loadEd25519PublicKey accepts a PEM file path, a raw 32-byte base64/hex key,
// or PEM text directly. Relative paths resolve against baseDir first.
func loadEd25519PublicKey(spec, baseDir string) (ed25519.PublicKey, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, fmt.Errorf("empty public key")
	}
	data := []byte(spec)
	if !strings.Contains(spec, "-----BEGIN") {
		candidates := []string{spec}
		if baseDir != "" && !filepath.IsAbs(spec) {
			candidates = append([]string{filepath.Join(baseDir, spec)}, candidates...)
		}
		for _, candidate := range candidates {
			if b, err := os.ReadFile(candidate); err == nil {
				data = b
				break
			}
		}
	}
	if block, _ := pem.Decode(data); block != nil {
		key, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse public key: %w", err)
		}
		pub, ok := key.(ed25519.PublicKey)
		if !ok {
			return nil, fmt.Errorf("public key is not Ed25519")
		}
		return pub, nil
	}
	raw := strings.TrimSpace(string(data))
	if b, err := base64.StdEncoding.DecodeString(raw); err == nil && len(b) == ed25519.PublicKeySize {
		return ed25519.PublicKey(b), nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(raw); err == nil && len(b) == ed25519.PublicKeySize {
		return ed25519.PublicKey(b), nil
	}
	if b, err := hex.DecodeString(raw); err == nil && len(b) == ed25519.PublicKeySize {
		return ed25519.PublicKey(b), nil
	}
	return nil, fmt.Errorf("public key is neither PEM, base64, nor hex Ed25519 material")
}

// signLockFile signs the deterministic lock body and writes signer/signature
// into the lock. The payload excludes those two fields.
func signLockFile(lockPath, keyPath string) error {
	lock, err := loadLock(lockPath)
	if err != nil {
		return err
	}
	if lock == nil {
		return fmt.Errorf("%s does not exist; generate it with -lock first", lockPath)
	}
	priv, err := loadEd25519PrivateKey(keyPath)
	if err != nil {
		return err
	}
	pub := priv.Public().(ed25519.PublicKey)
	payload := []byte(renderLockBody(lock, false))
	lock.Signer = hex.EncodeToString(pub)
	lock.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, payload))
	return writeLock(lockPath, lock)
}

func verifyLockFile(lockPath, pubSpec string) error {
	lock, err := loadLock(lockPath)
	if err != nil {
		return err
	}
	if lock == nil {
		return fmt.Errorf("%s does not exist", lockPath)
	}
	if lock.Signature == "" {
		return fmt.Errorf("%s is not signed", lockPath)
	}
	pub, err := loadEd25519PublicKey(pubSpec, filepath.Dir(lockPath))
	if err != nil {
		return err
	}
	return verifyLockWithPublicKey(lock, pub)
}

func verifyLockWithPublicKey(lock *LockFile, pub ed25519.PublicKey) error {
	if lock == nil || lock.Signature == "" {
		return fmt.Errorf("lock is not signed")
	}
	if lock.Signer != "" && !strings.EqualFold(lock.Signer, hex.EncodeToString(pub)) {
		return fmt.Errorf("lock signer %s does not match trusted key %s", lock.Signer, hex.EncodeToString(pub))
	}
	sig, err := base64.StdEncoding.DecodeString(lock.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return fmt.Errorf("lock has malformed Ed25519 signature")
	}
	payload := []byte(renderLockBody(lock, false))
	if !ed25519.Verify(pub, payload, sig) {
		return fmt.Errorf("lock signature verification failed (contents were modified or signed by another key)")
	}
	return nil
}

// verifyLockSignature enforces the optional lock signature at build time.
// Unsigned locks remain valid unless AHOY_REQUIRE_LOCK_SIGNATURE=1. A signed
// lock always needs a trusted key from AHOY_LOCK_PUBKEY or [package]
// public_key, and a signer mismatch is fatal.
func verifyLockSignature(lock *LockFile, dir string, m *PackageManifest) error {
	require := os.Getenv("AHOY_REQUIRE_LOCK_SIGNATURE") == "1"
	if lock == nil || lock.Signature == "" {
		if require {
			return fmt.Errorf("ahoy.lock is unsigned but AHOY_REQUIRE_LOCK_SIGNATURE=1")
		}
		return nil
	}
	spec := strings.TrimSpace(os.Getenv("AHOY_LOCK_PUBKEY"))
	if spec == "" && m != nil {
		spec = strings.TrimSpace(m.PublicKey)
	}
	if spec == "" {
		return fmt.Errorf("ahoy.lock is signed by %s but no trusted key is configured (set AHOY_LOCK_PUBKEY or [package] public_key)", lock.Signer)
	}
	pub, err := loadEd25519PublicKey(spec, dir)
	if err != nil {
		return fmt.Errorf("trusted lock public key: %w", err)
	}
	return verifyLockWithPublicKey(lock, pub)
}
