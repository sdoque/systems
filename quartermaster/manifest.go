/*******************************************************************************
 * Copyright (c) 2026 Synecdoque
 *
 * Permission is hereby granted, free of charge, to any person obtaining a copy
 * of this software and associated documentation files (the "Software"), to deal
 * in the Software without restriction, including without limitation the rights
 * to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
 * copies of the Software, subject to the following conditions:
 *
 * The software is licensed under the MIT License. See the LICENSE file in this repository for details.
 *
 * Contributors:
 *   Jan A. van Deventer, Luleå - initial implementation
 ***************************************************************************SDG*/

// The release manifest: what a release is, how it is signed on the build
// machine and how a host decides to believe it.

package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// manifestVersion names the manifest's format, so a host refuses a manifest it
// cannot read correctly rather than half-reading it.
const manifestVersion = "ReleaseManifest_v1"

// Manifest is a signed list of the binaries in one release.
//
// It is published beside the binaries with its signature in a second file,
// <manifest>.sig. The signature is over the manifest's exact bytes, and it is
// checked before the manifest is parsed: nothing in an unverified manifest is
// read, not even its version.
type Manifest struct {
	Version string `json:"version"`
	Release string `json:"release"`
	// Issued is when the manifest was signed. A host installs a manifest only
	// if it is newer than the last one it installed, so an old release that
	// was properly signed cannot be replayed to take a host back to it.
	Issued  time.Time       `json:"issued"`
	Systems []ManifestEntry `json:"systems"`
}

// ManifestEntry is one binary of the release.
type ManifestEntry struct {
	// Name is the system's directory name, as in rpiExec: esr, maitreD.
	Name string `json:"name"`
	// File is where to fetch the binary, relative to the manifest's own URL.
	// Relative so that one signed manifest serves from wherever it is
	// published, and so that the binaries come from the server the manifest
	// came from.
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// A system's name becomes a directory and a systemd unit on the host, so it is
// held to the characters both accept and that cannot climb out of a directory.
var systemName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// errBadSignature is kept distinct because it is not a network fault and must
// not be treated as one: a manifest that fails its signature was altered, or
// was signed with another key, and retrying will not change that.
var errBadSignature = errors.New("the manifest's signature does not verify against the configured public key")

// openManifest verifies a manifest's signature and then reads it.
func openManifest(body, sigText []byte, key ed25519.PublicKey) (*Manifest, error) {
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sigText)))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return nil, errBadSignature
	}
	if !ed25519.Verify(key, body, sig) {
		return nil, errBadSignature
	}
	var m Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("the signed manifest is not readable: %w", err)
	}
	if err := m.check(); err != nil {
		return nil, err
	}
	return &m, nil
}

// check refuses a manifest that is signed but malformed. Signed means it came
// from the build machine, not that the build machine was right.
func (m *Manifest) check() error {
	if m.Version != manifestVersion {
		return fmt.Errorf("the manifest's format is %q, and this quartermaster reads %q", m.Version, manifestVersion)
	}
	if m.Issued.IsZero() {
		return errors.New("the manifest carries no issue time")
	}
	seen := make(map[string]bool)
	for _, e := range m.Systems {
		if !systemName.MatchString(e.Name) {
			return fmt.Errorf("the manifest names a system %q, which is not a usable name", e.Name)
		}
		if seen[e.Name] {
			return fmt.Errorf("the manifest lists %s twice", e.Name)
		}
		seen[e.Name] = true
		if !sha256Hex.MatchString(e.SHA256) {
			return fmt.Errorf("the manifest's hash for %s is not a SHA-256 in lowercase hex", e.Name)
		}
		if e.Size <= 0 {
			return fmt.Errorf("the manifest gives %s no size", e.Name)
		}
		u, err := url.Parse(e.File)
		if err != nil || e.File == "" || u.IsAbs() || u.Host != "" || strings.HasPrefix(e.File, "/") {
			return fmt.Errorf("the manifest's file for %s, %q, is not a path relative to the manifest", e.Name, e.File)
		}
	}
	return nil
}

// coreOrder is the order the core systems are updated in, after every
// application system on the host.
//
// Applications first, while the core that certifies and registers them is the
// one already known to work. Then the registrar, orchestrator and authorizer.
// Then the CA. Then the maitreD, because every other system's re-enrollment
// needs it, and a maitreD that does not come back leaves nothing on the host
// able to enroll. The quartermaster last, because updating itself ends the
// process doing the updating.
var coreOrder = []string{"esr", "orchestrator", "authorizer", "ca", "maitreD", "quartermaster"}

// rolloutOrder returns the entries in the order they are installed.
// Applications keep the manifest's order among themselves.
func rolloutOrder(entries []ManifestEntry) []ManifestEntry {
	rank := func(name string) int {
		for i, c := range coreOrder {
			if c == name {
				return i + 1
			}
		}
		return 0
	}
	out := append([]ManifestEntry(nil), entries...)
	sort.SliceStable(out, func(i, j int) bool { return rank(out[i].Name) < rank(out[j].Name) })
	return out
}

// parsePublicKey reads the public key a host checks manifests against: the 32
// raw bytes of an Ed25519 key in standard base64, as -keygen prints it.
func parsePublicKey(s string) (ed25519.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return nil, fmt.Errorf("the public key is not base64: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("the public key is %d bytes; an Ed25519 key is %d", len(raw), ed25519.PublicKeySize)
	}
	return ed25519.PublicKey(raw), nil
}

//-------------------------------------The build machine's side

// generateKey writes a new signing key to path and returns the public half in
// the form the quartermaster's configuration takes.
//
// It refuses to overwrite: replacing the key strands every host configured with
// the old public key, and that should take deleting a file, not a typo.
func generateKey(path string) (string, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	if err := pem.Encode(f, &pem.Block{Type: "PRIVATE KEY", Bytes: der}); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(pub), nil
}

// readPrivateKey reads a key written by generateKey.
func readPrivateKey(path string) (ed25519.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, fmt.Errorf("%s holds no PEM private key", path)
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	priv, ok := key.(ed25519.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%s holds a %T, not an Ed25519 key", path, key)
	}
	return priv, nil
}

// buildManifest lists every system in a staging tree that has a binary with
// the given suffix: <root>/<name>/<name><suffix>. prefix is put in front of
// each file's path, for a manifest published somewhere other than the tree's
// root — "../0.4.5/" for a cloud's manifest kept beside the release folders.
func buildManifest(root, suffix, release, prefix string, issued time.Time) (*Manifest, error) {
	dirs, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	m := &Manifest{Version: manifestVersion, Release: release, Issued: issued.UTC().Truncate(time.Second)}
	for _, d := range dirs {
		if !d.IsDir() || !systemName.MatchString(d.Name()) {
			continue
		}
		file := d.Name() + "/" + d.Name() + suffix
		sum, size, err := hashFile(filepath.Join(root, filepath.FromSlash(file)))
		if errors.Is(err, os.ErrNotExist) {
			continue // a folder without this platform's binary, like ca/'s whitelist
		}
		if err != nil {
			return nil, err
		}
		m.Systems = append(m.Systems, ManifestEntry{Name: d.Name(), File: prefix + file, SHA256: sum, Size: size})
	}
	if len(m.Systems) == 0 {
		return nil, fmt.Errorf("no binary named <system>/<system>%s under %s", suffix, root)
	}
	return m, m.check()
}

// signManifest returns the manifest's bytes and the signature file's contents.
func signManifest(m *Manifest, key ed25519.PrivateKey) (body, sig []byte, err error) {
	body, err = json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	body = append(body, '\n')
	sig = []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key, body)) + "\n")
	return body, sig, nil
}

// hashFile returns a file's SHA-256 in lowercase hex and its size.
func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
