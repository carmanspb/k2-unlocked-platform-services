package main

import (
	"bytes"
	"crypto/md5"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const eth0 = "class/net/eth0"

// Use the legacy Allwinner GMAC identity mapping. MD5 is used for hardware
// identity compatibility, not for authentication or security.
func stockEthernetMAC(sid []byte) (net.HardwareAddr, error) {
	if len(sid) != 16 || bytes.Equal(sid, make([]byte, 16)) ||
		bytes.Equal(sid, bytes.Repeat([]byte{0xff}, 16)) {
		return nil, errors.New("invalid Ethernet chip ID")
	}
	digest := md5.Sum(sid)
	mac := make(net.HardwareAddr, 6)
	for i := range mac {
		mac[i] = digest[i*2]
	}
	mac[0] = (mac[0] &^ 1) | 2
	return mac, nil
}

func compatible(path, value string) (bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	return bytes.Contains(append([]byte{0}, raw...), []byte("\x00"+value+"\x00")), nil
}

func readEthernetSID(root string) ([]byte, error) {
	// Linux's sunxi-sid driver exposes the D1 OTP under the NVMEM bus.
	// Both K2 Plus and Pro device trees define chipid@0 as exactly 16 bytes.
	providers, err := filepath.Glob(filepath.Join(root, "bus/nvmem/devices/sunxi-sid*"))
	if err != nil {
		return nil, err
	}
	if len(providers) != 1 {
		return nil, errors.New("expected one sunxi-sid NVMEM provider")
	}
	provider := providers[0]
	ok, err := compatible(filepath.Join(provider, "of_node/compatible"), "allwinner,sun20i-d1-sid")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("unexpected SID provider")
	}
	f, err := os.Open(filepath.Join(provider, "nvmem"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sid := make([]byte, 16)
	_, err = io.ReadFull(f, sid)
	return sid, err
}

func ethernetNeedsMAC(root string) (bool, error) {
	path := filepath.Join(root, eth0)
	if _, err := os.Stat(path); err != nil {
		return false, ignoreMissing(err)
	}
	ok, err := compatible(filepath.Join(path, "device/of_node/compatible"), "allwinner,sun20i-d1-emac")
	if err != nil || !ok {
		return false, ignoreMissing(err)
	}
	flags, err := os.ReadFile(filepath.Join(path, "flags"))
	if err != nil {
		return false, err
	}
	value, err := strconv.ParseUint(strings.TrimSpace(string(flags)), 0, 32)
	if err != nil || value&syscall.IFF_UP != 0 {
		return false, err
	}
	assignment, err := os.ReadFile(filepath.Join(path, "addr_assign_type"))
	if err != nil {
		return false, err
	}
	// NET_ADDR_RANDOM (1) is stmmac's fallback when neither DT nor hardware
	// supplied a valid address. Preserve other address sources, including
	// an explicitly assigned address on a repeat invocation.
	switch strings.TrimSpace(string(assignment)) {
	case "0", "2", "3":
		return false, nil
	case "1":
		return true, nil
	default:
		return false, errors.New("unknown Ethernet address assignment type")
	}
}

func ignoreMissing(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func prepareEthernetMAC(root string, set func(net.HardwareAddr) error) error {
	needed, err := ethernetNeedsMAC(root)
	if err != nil || !needed {
		return err
	}
	sid, err := readEthernetSID(root)
	if err != nil {
		return err
	}
	mac, err := stockEthernetMAC(sid)
	if err != nil {
		return err
	}
	return set(mac)
}

func setEthernetMAC(mac net.HardwareAddr) error {
	return exec.Command("/sbin/ip", "link", "set", "dev", "eth0", "address", mac.String()).Run()
}
