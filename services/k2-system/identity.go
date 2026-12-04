package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

const (
	factoryOffset = 0x600000
	factoryBlock  = 0x1000
	factoryMagic  = 0x17253948
	maxSlots      = 32
	recordSize    = 0xc68
)

type identity struct {
	model    string
	serial   string
	hostname string
}

type identityCache struct {
	mu    sync.Mutex
	read  func() (identity, error)
	value identity
}

func (cache *identityCache) get() (identity, error) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.value.model == "" {
		value, err := cache.read()
		if err != nil {
			return identity{}, err
		}
		cache.value = value
	}
	return cache.value, nil
}

func mirrored[T comparable](disk io.ReaderAt, slot int, parse func([]byte) (T, error)) (T, error) {
	var values [2]T
	var ok [2]bool
	for i := range values {
		offset := int64(factoryOffset + (2*slot+i)*factoryBlock)
		var block [factoryBlock]byte
		if _, err := disk.ReadAt(block[:], offset); err == nil {
			value, err := parse(block[:])
			values[i], ok[i] = value, err == nil
		}
	}
	var zero T
	switch {
	case ok[0] && ok[1] && values[0] != values[1]:
		return zero, fmt.Errorf("valid factory copies disagree for slot %d", slot)
	case ok[0]:
		return values[0], nil
	case ok[1]:
		return values[1], nil
	default:
		return zero, fmt.Errorf("factory slot %d has no valid copy", slot)
	}
}

// The keybox map is a sequence of NUL-separated name:size entries. The
// entry's position, starting at one, identifies the record slot.
func parseMap(block []byte) ([factoryBlock]byte, error) {
	var result [factoryBlock]byte
	if binary.LittleEndian.Uint32(block[factoryBlock-8:]) != factoryMagic ||
		binary.LittleEndian.Uint32(block[factoryBlock-4:]) != crc32.ChecksumIEEE(block[:factoryBlock-4]) {
		return result, errors.New("invalid factory map checksum or magic")
	}
	copy(result[:], block)
	return result, nil
}

func mapSlot(block []byte, name string) (int, error) {
	index := 0
	for slot := 1; slot <= maxSlots && len(block) > 0 && block[0] != 0; slot++ {
		entry, rest, ok := bytes.Cut(block, []byte{0})
		if !ok {
			return 0, errors.New("unterminated factory map entry")
		}
		block = rest
		label, length, ok := strings.Cut(string(entry), ":")
		if ok && label == name {
			size, err := strconv.Atoi(strings.TrimSpace(length))
			if err != nil || size != recordSize || index != 0 {
				return 0, errors.New("invalid factory map entry for requested name")
			}
			index = slot
		}
	}
	if index == 0 {
		return 0, errors.New("requested name absent from factory map")
	}
	return index, nil
}

func factoryValue(disk io.ReaderAt, block []byte, name string, valid func(string) bool) (string, error) {
	slot, err := mapSlot(block, name)
	if err != nil {
		return "", err
	}
	return mirrored(disk, slot, func(record []byte) (string, error) {
		const crcOffset = recordSize - 4
		if binary.LittleEndian.Uint32(record) != factoryMagic ||
			binary.LittleEndian.Uint32(record[crcOffset:]) != crc32.ChecksumIEEE(record[:crcOffset]) ||
			string(bytes.TrimRight(record[8:72], "\x00")) != name {
			return "", errors.New("invalid factory record checksum, magic, or name")
		}
		length := binary.LittleEndian.Uint32(record[96:])
		if length == 0 || length > 3072 {
			return "", errors.New("invalid factory payload length")
		}
		value := strings.TrimSuffix(string(record[100:100+length]), "\x00")
		if !valid(value) {
			return "", errors.New("invalid factory value")
		}
		return value, nil
	})
}

var serialPattern = regexp.MustCompile(`^[0-9a-fA-F]{14}$`)
var hostnamePattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

func readIdentity(disk io.ReaderAt) (identity, error) {
	factoryMap, err := mirrored(disk, 0, parseMap)
	if err != nil {
		return identity{}, err
	}
	models := map[string]string{"F008": "K2Plus", "F012": "K2Pro"}
	code, err := factoryValue(disk, factoryMap[:factoryBlock-8], "model", func(value string) bool {
		return models[value] != ""
	})
	if err != nil {
		return identity{}, err
	}
	serial, err := factoryValue(disk, factoryMap[:factoryBlock-8], "sn", serialPattern.MatchString)
	if err != nil {
		return identity{}, err
	}
	serial = strings.ToUpper(serial)
	return identity{models[code], serial, models[code] + "-" + serial[len(serial)-4:]}, nil
}

func readFactory(path string) (identity, error) {
	disk, err := os.Open(path)
	if err != nil {
		return identity{}, err
	}
	defer disk.Close()
	return readIdentity(disk)
}

func fallbackHostname(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 256))
	if err != nil {
		return "", err
	}
	hostname := strings.TrimSpace(string(raw))
	if !hostnamePattern.MatchString(hostname) {
		return "", errors.New("invalid fallback hostname")
	}
	return hostname, nil
}
