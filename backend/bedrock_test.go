// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/binary"
	"slices"
	"strings"
	"testing"
)

// pong is an unconnected pong carrying payload.
func pong(payload string) []byte {
	b := []byte{raknetUnconnectedPong}
	b = binary.BigEndian.AppendUint64(b, 1)
	b = binary.BigEndian.AppendUint64(b, 2)
	b = append(b, raknetMagic...)
	b = binary.BigEndian.AppendUint16(b, uint16(len(payload)))
	return append(b, payload...)
}

// Text longer than its field shows only cut and plain; counts outside
// 0..2^31-1 are left out.
func TestParsePongBounds(t *testing.T) {
	long := "\u00a7a" + strings.Repeat("W", 2000)
	info, err := parsePong(pong("MCPE;" + long + ";766;1.21.50;9223372036854775807;-1;123;" + long + ";Survival;1;;;"))
	if err != nil {
		t.Fatal(err)
	}
	if len(info.ServerName) != motdMax || info.ServerNameRaw != "" || len(info.Level) != fieldMax || info.LevelRaw != "" {
		t.Errorf("name %d raw %d, level %d raw %d bytes", len(info.ServerName), len(info.ServerNameRaw), len(info.Level), len(info.LevelRaw))
	}
	if info.PlayersOnline != nil || info.PlayersMax != nil {
		t.Errorf("counts %v %v, want none", info.PlayersOnline, info.PlayersMax)
	}
}

func TestParsePongPorts(t *testing.T) {
	info, err := parsePong(pong("MCPE;\u00a7bHello;766;1.21.50;3;20;123;\u00a7aWorld;Survival;1;19132;19133;"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Port4 != 19132 || info.Port6 != 19133 {
		t.Errorf("announced ports %d %d, want 19132 19133", info.Port4, info.Port6)
	}
	if info.ServerName != "Hello" || info.ServerNameRaw != "\u00a7bHello" || info.LevelRaw != "\u00a7aWorld" {
		t.Errorf("server name %q raw %q level raw %q", info.ServerName, info.ServerNameRaw, info.LevelRaw)
	}
}

func TestParsePongWeak(t *testing.T) {
	b := []byte{raknetUnconnectedPong}
	b = binary.BigEndian.AppendUint64(b, 1)
	b = binary.BigEndian.AppendUint64(b, 2)
	b = append(b, raknetMagic...)
	for name, pong := range map[string][]byte{
		"ends after the magic": b,
		"empty payload":        binary.BigEndian.AppendUint16(slices.Clone(b), 0),
	} {
		info, err := parsePong(pong)
		if err != nil || !info.weak {
			t.Errorf("%s: %+v %v, want a weak answer", name, info, err)
		}
	}
	if _, err := parsePong(b[:32]); err == nil {
		t.Errorf("a pong cut inside the magic was accepted")
	}
}
