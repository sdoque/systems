//go:build !linux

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

package main

import (
	"context"
	"errors"
	"time"
)

// The feedback is read through Linux's GPIO character device. Elsewhere the
// system builds, so its tests run on a development machine, and refuses to
// start.
var errNotLinux = errors.New("the feedback wires are read through Linux's GPIO character device; run parallax360 on the Raspberry Pi 5")

type edgeReader struct{}

func openEdges(gpios []int) (*edgeReader, error) { return nil, errNotLinux }

func (e *edgeReader) run(ctx context.Context, onEdge func(gpio uint32, rising bool, ns uint64, seq uint32, arrived time.Time)) error {
	return errNotLinux
}
