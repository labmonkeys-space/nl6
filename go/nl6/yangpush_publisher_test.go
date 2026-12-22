/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"net"
	"slices"
	"testing"
	"time"
)

// The NE8000 publisher description holds the decisions the exporter used to
// hard-wire: subscriptions 8, 9 and 10, the 3 s offset of 9, the sync
// push-update of 10, the 9-byte first-segment shortfall and the IPv4
// publisher id.
func TestYangPushPublisherNE8000(t *testing.T) {
	dev := &DeviceSimulator{IP: net.IPv4(10, 42, 0, 1), resourceFile: "huawei_ne8000.json"}
	p, ok := ypPublisherFor(dev)
	if !ok {
		t.Fatal("ypPublisherFor(huawei_ne8000) found no publisher")
	}
	var ids []uint32
	var offsets []time.Duration
	var syncs []bool
	for _, s := range p.Subs {
		ids = append(ids, s.ID)
		offsets = append(offsets, s.Offset)
		syncs = append(syncs, s.SyncAtStart)
	}
	if want := []uint32{6, 8, 11, 12}; !slices.Equal(ids, want) {
		t.Errorf("sub ids = %v, want %v", ids, want)
	}
	if want := []time.Duration{time.Second, 0, 0, 2 * time.Second}; !slices.Equal(offsets, want) {
		t.Errorf("offsets = %v, want %v", offsets, want)
	}
	if want := []bool{false, false, true, false}; !slices.Equal(syncs, want) {
		t.Errorf("SyncAtStart = %v, want %v", syncs, want)
	}
	if p.ChangeUpdate == nil {
		t.Error("ChangeUpdate is nil; the NE8000 sends push-change-update")
	}
	if p.FirstSegShortfall != 9 {
		t.Errorf("FirstSegShortfall = %d, want 9", p.FirstSegShortfall)
	}
	if got := p.PublisherID(net.IPv4(10, 42, 0, 1)); got != 0x0A2A0001 {
		t.Errorf("PublisherID = %#x, want 0x0A2A0001", got)
	}
	if !SupportsYangPush("huawei_ne8000.json") {
		t.Error("SupportsYangPush(huawei_ne8000.json) = false")
	}
	if SupportsYangPush("asr9k.json") {
		t.Error("SupportsYangPush(asr9k.json) = true")
	}
}

// Every subscription of every publisher names the data it reads. The zero
// ypSource is no source, so a subscription literal that forgets its Source
// fails here instead of encoding some other subtree.
func TestYangPushPublisherSubsNameASource(t *testing.T) {
	for name, p := range ypPublishers {
		for _, s := range p.Subs {
			if s.Source == ypSourceNone {
				t.Errorf("%s subscription %d names no source", name, s.ID)
			}
		}
	}
}
