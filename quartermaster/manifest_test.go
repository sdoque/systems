package main

import (
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stage writes a staging tree: one folder per system with its binary.
func stage(t *testing.T, binaries map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range binaries {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name+"_rpi64"), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func newKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "release.pem")
	pubText, err := generateKey(path)
	if err != nil {
		t.Fatal(err)
	}
	priv, err := readPrivateKey(path)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := parsePublicKey(pubText)
	if err != nil {
		t.Fatal(err)
	}
	if !pub.Equal(priv.Public()) {
		t.Fatal("the printed public key is not the stored key's")
	}
	return pub, priv
}

func TestSignedManifestRoundTrip(t *testing.T) {
	pub, priv := newKey(t)
	root := stage(t, map[string]string{"esr": "registrar", "thermostat": "controller"})
	// A folder with no binary of this platform, as ca/ holds the whitelist.
	os.MkdirAll(filepath.Join(root, "ca"), 0o755)
	os.WriteFile(filepath.Join(root, "ca", "whitelist.json"), []byte("[]"), 0o644)

	m, err := buildManifest(root, "_rpi64", "0.4.5", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Systems) != 2 {
		t.Fatalf("listed %d systems, want 2: %+v", len(m.Systems), m.Systems)
	}
	body, sig, err := signManifest(m, priv)
	if err != nil {
		t.Fatal(err)
	}
	got, err := openManifest(body, sig, pub)
	if err != nil {
		t.Fatal(err)
	}
	if got.Release != "0.4.5" || got.Systems[0].Name != "esr" || got.Systems[0].File != "esr/esr_rpi64" {
		t.Fatalf("read back %+v", got)
	}
	sum, _, _ := hashFile(filepath.Join(root, "esr", "esr_rpi64"))
	if got.Systems[0].SHA256 != sum {
		t.Fatal("the manifest's hash is not the binary's")
	}
}

func TestManifestSignatureIsChecked(t *testing.T) {
	pub, priv := newKey(t)
	otherPub, _ := newKey(t)
	m, err := buildManifest(stage(t, map[string]string{"esr": "x"}), "_rpi64", "1", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	body, sig, _ := signManifest(m, priv)

	tampered := []byte(strings.Replace(string(body), `"release": "1"`, `"release": "2"`, 1))
	if _, err := openManifest(tampered, sig, pub); !errors.Is(err, errBadSignature) {
		t.Fatalf("a changed manifest: got %v", err)
	}
	if _, err := openManifest(body, sig, otherPub); !errors.Is(err, errBadSignature) {
		t.Fatalf("another key: got %v", err)
	}
	if _, err := openManifest(body, []byte("not base64!"), pub); !errors.Is(err, errBadSignature) {
		t.Fatalf("a garbled signature: got %v", err)
	}
}

func TestSignedButMalformedManifestsAreRefused(t *testing.T) {
	good := ManifestEntry{Name: "esr", File: "esr/esr_rpi64", SHA256: strings.Repeat("a", 64), Size: 1}
	cases := map[string]func(*ManifestEntry){
		"a name that climbs":        func(e *ManifestEntry) { e.Name = "../etc" },
		"an uppercase hash":         func(e *ManifestEntry) { e.SHA256 = strings.Repeat("A", 64) },
		"no size":                   func(e *ManifestEntry) { e.Size = 0 },
		"another server":            func(e *ManifestEntry) { e.File = "https://elsewhere.example/esr_rpi64" },
		"a host-relative reference": func(e *ManifestEntry) { e.File = "//elsewhere.example/esr_rpi64" },
		"an absolute path":          func(e *ManifestEntry) { e.File = "/esr_rpi64" },
	}
	for name, spoil := range cases {
		e := good
		spoil(&e)
		m := Manifest{Version: manifestVersion, Release: "1", Issued: time.Now(), Systems: []ManifestEntry{e}}
		if err := m.check(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	twice := Manifest{Version: manifestVersion, Release: "1", Issued: time.Now(), Systems: []ManifestEntry{good, good}}
	if twice.check() == nil {
		t.Error("a system listed twice was accepted")
	}
	channel := good
	channel.File = "../0.4.5/esr/esr_rpi64"
	m := Manifest{Version: manifestVersion, Release: "1", Issued: time.Now(), Systems: []ManifestEntry{channel}}
	if err := m.check(); err != nil {
		t.Errorf("a manifest kept beside the release folders was refused: %v", err)
	}
}

func TestRolloutOrder(t *testing.T) {
	var entries []ManifestEntry
	for _, n := range []string{"quartermaster", "maitreD", "thermostat", "ca", "esr", "collector", "authorizer", "orchestrator"} {
		entries = append(entries, ManifestEntry{Name: n})
	}
	var got []string
	for _, e := range rolloutOrder(entries) {
		got = append(got, e.Name)
	}
	want := "thermostat collector esr orchestrator authorizer ca maitreD quartermaster"
	if strings.Join(got, " ") != want {
		t.Fatalf("order %v, want %s", got, want)
	}
}

func TestKeygenDoesNotOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "release.pem")
	if _, err := generateKey(path); err != nil {
		t.Fatal(err)
	}
	if _, err := generateKey(path); err == nil {
		t.Fatal("a second keygen replaced the key")
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("the key is readable by others: %v", info.Mode().Perm())
	}
}
