package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func runKeygenCommand(args []string) int {
	fs := flag.NewFlagSet("ahoy keygen", flag.ContinueOnError)
	outDir := fs.String("o", ".", "directory for the generated keypair")
	name := fs.String("name", "ahoy-signing", "base filename (writes NAME.key and NAME.pub)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	priv, pub, err := generateLockSigningKey(*outDir, *name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ahoy keygen: %v\n", err)
		return 1
	}
	fmt.Printf("Wrote private key %s (mode 0600)\n", priv)
	fmt.Printf("Wrote public key  %s\n", pub)
	fmt.Printf("Trust it with [package] public_key = %q or AHOY_LOCK_PUBKEY=%s\n", pub, pub)
	return 0
}

func lockPathFromFlags(f, lock string) string {
	if lock != "" {
		return lock
	}
	dir := "."
	if f != "" {
		if abs, err := filepath.Abs(f); err == nil {
			dir = filepath.Dir(abs)
		}
	}
	return filepath.Join(dir, "ahoy.lock")
}

func runSignLockCommand(args []string) int {
	fs := flag.NewFlagSet("ahoy sign-lock", flag.ContinueOnError)
	key := fs.String("key", "", "Ed25519 private key PEM file")
	lockPath := fs.String("lock", "", "lockfile path (default: ahoy.lock next to -f)")
	source := fs.String("f", "", "source file whose directory contains ahoy.lock")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *key == "" {
		fmt.Fprintln(os.Stderr, "ahoy sign-lock: -key is required")
		return 2
	}
	path := lockPathFromFlags(*source, *lockPath)
	if err := signLockFile(path, *key); err != nil {
		fmt.Fprintf(os.Stderr, "ahoy sign-lock: %v\n", err)
		return 1
	}
	fmt.Printf("Signed %s\n", path)
	return 0
}

func runVerifyLockCommand(args []string) int {
	fs := flag.NewFlagSet("ahoy verify-lock", flag.ContinueOnError)
	key := fs.String("key", os.Getenv("AHOY_LOCK_PUBKEY"), "Ed25519 public key (PEM path, base64 or hex; defaults to AHOY_LOCK_PUBKEY)")
	lockPath := fs.String("lock", "", "lockfile path (default: ahoy.lock next to -f)")
	source := fs.String("f", "", "source file whose directory contains ahoy.lock")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *key == "" {
		fmt.Fprintln(os.Stderr, "ahoy verify-lock: -key is required (or set AHOY_LOCK_PUBKEY)")
		return 2
	}
	path := lockPathFromFlags(*source, *lockPath)
	if err := verifyLockFile(path, *key); err != nil {
		fmt.Fprintf(os.Stderr, "ahoy verify-lock: FAILED: %v\n", err)
		return 1
	}
	fmt.Printf("OK %s signature verified\n", path)
	return 0
}
