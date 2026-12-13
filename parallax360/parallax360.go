/*******************************************************************************
 * Copyright (c) 2026 Synecdoque
 *
 * Permission is hereby granted, free of charge, to any person obtaining a copy
 * of this software and associated documentation files (the "Software"), to deal
 * in the Software without restriction, including without limitation the rights
 * to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
 * copies of the Software, subject to the following conditions:
 *
 * The software is licensed under the MIT License. See the LICENSE file in this
 * repository for details.
 *
 * Contributors:
 *   Jan A. van Deventer, Luleå - initial implementation
 ***************************************************************************SDG*/

// parallax360 drives a Parallax ActivityBot 360° whose Propeller board has been
// replaced by a Raspberry Pi 5: two Feedback 360° High-Speed Servos, commanded
// by the Pi's hardware PWM and measured by their own Hall-effect angle sensors.
// It offers the wheels and the vehicle as the loader does, so the same pilots
// drive both.
package main

import (
	"context"
	"crypto/x509/pkix"
	"encoding/json"
	"log"
	"net/http"
	"time"

	"github.com/sdoque/mbaigo/components"
	"github.com/sdoque/mbaigo/usecases"
)

func main() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sys := components.NewSystem("parallax360", ctx)
	usecases.WatchShutdown(&sys, cancel)

	sys.Husk = &components.Husk{
		Description: "drives a Parallax ActivityBot 360° with Feedback 360° servos from a Raspberry Pi 5",
		Details:     map[string][]string{"Developer": {"Synecdoque"}},
		Host:        components.NewDevice(),
		ProtoPort:   map[string]int{"https": 30159, "http": 20159, "coap": 0},
		InfoLink:    "https://github.com/sdoque/systems/tree/main/parallax360",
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
		uas, cleanup := newResource(uac, &sys)
		defer cleanup()
		for _, ua := range uas {
			sys.UAssets[ua.GetName()] = ua
		}
	}

	usecases.RequestCertificate(&sys)
	usecases.RegisterServices(&sys)
	go usecases.SetoutServers(&sys)

	<-sys.Ctx.Done()
	log.Println("shutting down system", sys.Name)
	time.Sleep(2 * time.Second)
}

func serving(t *Traits, w http.ResponseWriter, r *http.Request, servicePath string) {
	switch servicePath {
	case "setpoint":
		t.setpointService(w, r)
	case "speed":
		t.speedService(w, r)
	case "travel":
		t.travelService(w, r)
	case "distance":
		t.distanceService(w, r)
	case "control":
		t.controlService(w, r)
	case "stop":
		t.stopService(w, r)
	case "velocity":
		t.velocityService(w, r)
	case "curvature":
		t.curvatureService(w, r)
	case "speedLimit":
		t.speedLimitService(w, r)
	case "curvatureLimit":
		t.curvatureLimitService(w, r)
	default:
		http.Error(w, "Invalid service path", http.StatusBadRequest)
	}
}
