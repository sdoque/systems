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

// quartermaster keeps a host's systems at the release its cloud follows. It
// reads a signed manifest from the release server, installs what changed in
// a fixed order, checks that each system comes back certified, and puts the
// previous binary back when one does not. It takes no instructions over the
// network: it pulls, and it reports.
//
// The same binary signs releases on the build machine: -keygen and -sign.
package main

import (
	"context"
	"crypto/x509/pkix"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/sdoque/mbaigo/components"
	"github.com/sdoque/mbaigo/usecases"
)

func main() {
	keygen := flag.String("keygen", "", "write a new signing key to this file and print its public key, then exit")
	sign := flag.Bool("sign", false, "write a signed manifest of a staging tree, then exit")
	key := flag.String("key", "", "with -sign: the signing key")
	root := flag.String("root", "", "with -sign: the staging tree, one folder per system")
	release := flag.String("release", "", "with -sign: the release's version")
	prefix := flag.String("prefix", "", "with -sign: put before each binary's path, for a manifest published away from the tree's root")
	suffix := flag.String("suffix", "_rpi64", "with -sign: the platform's binary suffix")
	out := flag.String("out", "", "with -sign: the manifest to write; its signature goes beside it as .sig")
	flag.Parse()

	switch {
	case *keygen != "":
		pub, err := generateKey(*keygen)
		if err != nil {
			log.Fatalf("keygen: %v", err)
		}
		fmt.Printf("wrote %s; keep it off the hosts.\npublicKey for every quartermaster: %s\n", *keygen, pub)
		return
	case *sign:
		if err := signTree(*key, *root, *release, *prefix, *suffix, *out); err != nil {
			log.Fatalf("sign: %v", err)
		}
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sys := components.NewSystem("quartermaster", ctx)
	usecases.WatchShutdown(&sys, cancel)

	sys.Husk = &components.Husk{
		Description: "keeps this host's systems at the release its cloud follows, and reports what it runs",
		Details:     map[string][]string{"Developer": {"Synecdoque"}},
		Host:        components.NewDevice(),
		ProtoPort:   map[string]int{"https": 30109, "http": 20109, "coap": 0},
		InfoLink:    "https://github.com/sdoque/systems/tree/main/quartermaster",
		DName: pkix.Name{
			CommonName:         sys.Name,
			Organization:       []string{"Synecdoque"},
			OrganizationalUnit: []string{"Systems"},
			Locality:           []string{"Luleå"},
			Province:           []string{"Norrbotten"},
			Country:            []string{"SE"},
		},
		RegistrarChan: make(chan *components.CoreSystem, 1),
		Messengers:    make(map[string]int),
	}

	assetTemplate := initTemplate()
	sys.UAssets[assetTemplate.GetName()] = assetTemplate

	rawResources, err := usecases.Configure(&sys)
	if err != nil {
		log.Fatalf("configuration error: %v\n", err)
	}
	sys.UAssets = make(map[string]*components.UnitAsset)
	for _, raw := range rawResources {
		var uac usecases.ConfigurableAsset
		if err := json.Unmarshal(raw, &uac); err != nil {
			log.Fatalf("resource configuration error: %+v\n", err)
		}
		ua, cleanup := newResource(uac, &sys)
		defer cleanup()
		sys.UAssets[ua.GetName()] = ua
	}

	usecases.RequestCertificate(&sys)
	usecases.RegisterServices(&sys)
	go usecases.SetoutServers(&sys)

	<-sys.Ctx.Done()
	log.Println("shutting down system", sys.Name)
	time.Sleep(2 * time.Second)
}

// serving handles the resources services. NOTE: it expects those names from the request URL path
func serving(t *Traits, w http.ResponseWriter, r *http.Request, servicePath string) {
	switch servicePath {
	case "installation":
		t.installation(w, r)
	default:
		http.Error(w, "Invalid service request [Do not modify the services subpath in the configuration file]", http.StatusBadRequest)
	}
}

// signTree writes a signed manifest of every binary in a staging tree.
func signTree(keyPath, root, release, prefix, suffix, out string) error {
	if keyPath == "" || root == "" || release == "" || out == "" {
		return fmt.Errorf("-sign needs -key, -root, -release and -out")
	}
	priv, err := readPrivateKey(keyPath)
	if err != nil {
		return err
	}
	m, err := buildManifest(root, suffix, release, prefix, time.Now())
	if err != nil {
		return err
	}
	body, sig, err := signManifest(m, priv)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(out, body, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(out+".sig", sig, 0o644); err != nil {
		return err
	}
	fmt.Printf("wrote %s and %s: release %s, %d systems\n", out, out+".sig", release, len(m.Systems))
	return nil
}
