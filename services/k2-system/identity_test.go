package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/control"
)

func TestFactoryMirrors(t *testing.T) {
	disk := make([]byte, factoryOffset+6*factoryBlock)
	block := func(i int) []byte {
		start := factoryOffset + i*factoryBlock
		return disk[start : start+factoryBlock]
	}
	writeMap := func(dst []byte) {
		copy(dst, "sn:3176 \x00model:3176 \x00")
		binary.LittleEndian.PutUint32(dst[factoryBlock-8:], factoryMagic)
		binary.LittleEndian.PutUint32(dst[factoryBlock-4:], crc32.ChecksumIEEE(dst[:factoryBlock-4]))
	}
	writeRecord := func(dst []byte, name, value string) {
		clear(dst)
		binary.LittleEndian.PutUint32(dst, factoryMagic)
		copy(dst[8:], name)
		binary.LittleEndian.PutUint32(dst[96:], uint32(len(value)))
		copy(dst[100:], value)
		binary.LittleEndian.PutUint32(dst[recordSize-4:], crc32.ChecksumIEEE(dst[:recordSize-4]))
	}
	writeMap(block(0))
	writeMap(block(1))
	writeRecord(block(2), "sn", "ABCDEF123465DF")
	writeRecord(block(3), "sn", "ABCDEF123465DF")
	writeRecord(block(4), "model", "F008")
	writeRecord(block(5), "model", "F008")
	block(0)[0] ^= 1
	block(2)[100] ^= 1

	value, err := readIdentity(bytes.NewReader(disk))
	if err != nil || value.hostname != "K2Plus-65DF" {
		t.Fatalf("hostname = %q, error = %v", value.hostname, err)
	}

	writeRecord(block(4), "model", "F012")
	if _, err := readIdentity(bytes.NewReader(disk)); err == nil || !strings.Contains(err.Error(), "disagree") {
		t.Fatalf("expected disagreement; got %v", err)
	}
}

func TestIdentitySocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "system.sock")
	listener, err := listen(path, -1)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	cache := &identityCache{read: func() (identity, error) {
		calls++
		return identity{model: "K2Plus", serial: "ABCDEF123465DF", hostname: "K2Plus-65DF"}, nil
	}}
	done := make(chan error, 1)
	go func() { done <- serve(ctx, listener, identityMethods(cache, "")) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		if calls != 1 {
			t.Errorf("factory read count = %d", calls)
		}
	}()
	for _, item := range []struct{ field, want string }{
		{"model", "K2Plus"}, {"hostname", "K2Plus-65DF"}, {"serial", "ABCDEF123465DF"},
	} {
		var got map[string]string
		err := control.Call(ctx, path, "factory."+item.field, &got)
		if err != nil || got[item.field] != item.want {
			t.Fatalf("%s = %v, %v", item.field, got, err)
		}
	}
}
