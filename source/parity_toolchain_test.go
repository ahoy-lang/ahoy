package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestTransitiveLockResolutionAndSigning(t *testing.T) {
	root := t.TempDir()
	child := filepath.Join(root, "deps", "child")
	leaf := filepath.Join(root, "deps", "leaf")
	writeTestFile(t, filepath.Join(leaf, "ahoy.toml"), "[package]\nname = \"leaf\"\nversion = \"0.3.0\"\n")
	writeTestFile(t, filepath.Join(leaf, "leaf.ahoy"), "program leaf\n@ value || int do\n\treturn 3\n$\n")
	writeTestFile(t, filepath.Join(child, "ahoy.toml"), "[package]\nname = \"child\"\nversion = \"1.2.0\"\n\n[dependencies]\nleaf = \"../leaf\"\n")
	writeTestFile(t, filepath.Join(child, "child.ahoy"), "program child\n@ value || int do\n\treturn 2\n$\n")
	writeTestFile(t, filepath.Join(root, "ahoy.toml"), "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2026-11\"\n\n[dependencies]\nchild = \"deps/child@^1.0.0\"\n")
	writeTestFile(t, filepath.Join(root, "main.ahoy"), "program app\n@ main || do\n\tprint(\"ok\")\n$\n")

	manifest, err := LoadManifest(root)
	if err != nil || manifest == nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	lock, err := resolveLock(root, manifest)
	if err != nil {
		t.Fatalf("resolveLock: %v", err)
	}
	childEntry, ok := lock.Dependencies["child"]
	if !ok {
		t.Fatalf("direct dependency missing: %+v", lock.Dependencies)
	}
	if len(childEntry.Requires) != 1 || childEntry.Requires[0] != "child/leaf" {
		t.Fatalf("child requires edge wrong: %+v", childEntry.Requires)
	}
	leafEntry, ok := lock.Dependencies["child/leaf"]
	if !ok {
		t.Fatalf("transitive leaf dependency missing: %+v", lock.Dependencies)
	}
	if leafEntry.Version != "0.3.0" || leafEntry.Path != "deps/leaf" {
		t.Fatalf("transitive leaf entry wrong: %+v", leafEntry)
	}

	lockPath := filepath.Join(root, "ahoy.lock")
	if err := writeLock(lockPath, lock); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateLock(root, manifest, loaded); err != nil {
		t.Fatalf("unsigned lock should validate by default: %v", err)
	}
	t.Setenv("AHOY_REQUIRE_LOCK_SIGNATURE", "1")
	if err := validateLock(root, manifest, loaded); err == nil || !strings.Contains(err.Error(), "unsigned") {
		t.Fatalf("AHOY_REQUIRE_LOCK_SIGNATURE must reject unsigned lock, got %v", err)
	}
	t.Setenv("AHOY_REQUIRE_LOCK_SIGNATURE", "")

	priv, pub, err := generateLockSigningKey(root, "test-signing")
	if err != nil {
		t.Fatal(err)
	}
	if err := signLockFile(lockPath, priv); err != nil {
		t.Fatal(err)
	}
	if err := verifyLockFile(lockPath, pub); err != nil {
		t.Fatalf("verifyLockFile: %v", err)
	}
	signed, err := loadLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if signed.Signature == "" || signed.Signer == "" {
		t.Fatalf("signed lock missing signature/signer: %+v", signed)
	}

	// A signed lock without a trusted key is rejected at build validation.
	t.Setenv("AHOY_LOCK_PUBKEY", "")
	if err := verifyLockSignature(signed, root, manifest); err == nil || !strings.Contains(err.Error(), "trusted key") {
		t.Fatalf("signed lock without trusted key must fail, got %v", err)
	}
	// Trusted public key (env) accepts it.
	t.Setenv("AHOY_LOCK_PUBKEY", pub)
	if err := validateLock(root, manifest, signed); err != nil {
		t.Fatalf("signed lock with AHOY_LOCK_PUBKEY should validate: %v", err)
	}
	// Manifest [package] public_key also works without the env var.
	t.Setenv("AHOY_LOCK_PUBKEY", "")
	withPub := *manifest
	withPub.PublicKey = pub
	if err := validateLock(root, &withPub, signed); err != nil {
		t.Fatalf("signed lock with manifest public_key should validate: %v", err)
	}

	// Tampering with the signed body invalidates the signature.
	tampered := *signed
	tampered.Dependencies = map[string]LockedDependency{}
	for k, v := range signed.Dependencies {
		tampered.Dependencies[k] = v
	}
	le := tampered.Dependencies["child/leaf"]
	le.Checksum = "0000000000000000"
	tampered.Dependencies["child/leaf"] = le
	if err := writeLock(lockPath, &tampered); err != nil {
		t.Fatal(err)
	}
	if err := verifyLockFile(lockPath, pub); err == nil {
		t.Fatal("tampered signed lock verified")
	}
}

func TestReplHelpersAndDAPParsing(t *testing.T) {
	if got := transformReplLine("1 + 2"); got != "print(1 + 2)" {
		t.Fatalf("bare expression transform = %q", got)
	}
	if got := transformReplLine("x: int = 5"); got != "x: int = 5" {
		t.Fatalf("declaration transform = %q", got)
	}
	prog := buildReplProgram([]string{`import "math"`}, []string{"x: int = 2", "print(x)"})
	for _, want := range []string{"program ahoy_repl", `import "math"`, "x: int = 2", "print(x)"} {
		if !strings.Contains(prog, want) {
			t.Errorf("buildReplProgram missing %q:\n%s", want, prog)
		}
	}
	if got := miQuote(`a"b\c`); got != `"a\"b\\c"` {
		t.Fatalf("miQuote = %q", got)
	}
	frames := parseMIFrames(`frame={level="0",addr="0x1",func="main",file="main.ahoy",line="4"}`)
	if len(frames) != 1 || frames[0]["name"] != "main" || frames[0]["line"] != 4 {
		t.Fatalf("parseMIFrames = %#v", frames)
	}
	vars := parseMIVariables(`^done,variables=[{name="x",value="10"},{name="name",value="\"hi\""}]`)
	if len(vars) != 2 {
		t.Fatalf("parseMIVariables = %#v", vars)
	}
	seen := map[string]string{}
	for _, v := range vars {
		seen[v["name"].(string)] = v["value"].(string)
	}
	if seen["x"] != "10" || seen["name"] != `"hi"` {
		t.Fatalf("parseMIVariables = %#v", vars)
	}
}

func TestTestRunnerDirectivesParsing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sample_test.ahoy")
	writeTestFile(t, path, "program sample\n? expect: PASS done\n? expect-not: FAIL\n? expect-line: exact line\n? expect-exit: 0\n? timeout-ms: 1234\n@ main || do\n  print(\"PASS done\")\n$\n")
	spec, err := parseTestDirectives(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.Contains) != 1 || spec.Contains[0] != "PASS done" {
		t.Fatalf("Contains = %v", spec.Contains)
	}
	if len(spec.NotContains) != 1 || spec.NotContains[0] != "FAIL" {
		t.Fatalf("NotContains = %v", spec.NotContains)
	}
	if len(spec.Lines) != 1 || spec.Lines[0] != "exact line" {
		t.Fatalf("Lines = %v", spec.Lines)
	}
	if spec.ExitCode != 0 || spec.TimeoutMS != 1234 {
		t.Fatalf("ExitCode=%d TimeoutMS=%d", spec.ExitCode, spec.TimeoutMS)
	}
	files, err := discoverTestFiles([]string{dir})
	if err != nil || len(files) != 1 {
		t.Fatalf("discoverTestFiles = %v, %v", files, err)
	}
}
