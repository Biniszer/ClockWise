package organization

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"strings"
	"time"
)

var ErrInvalidPairingCode = errors.New("invalid pairing code")

const (
	PairingCodeLifetime = 15 * time.Minute
	pairingAlphabet     = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
)

func NewPairingCode() string {
	var raw [5]byte
	_, _ = rand.Read(raw[:])
	bits := uint64(raw[0])<<32 | uint64(raw[1])<<24 | uint64(raw[2])<<16 | uint64(raw[3])<<8 | uint64(raw[4])
	code := make([]byte, 8)
	for i := 7; i >= 0; i-- {
		code[i] = pairingAlphabet[bits&31]
		bits >>= 5
	}
	return string(code)
}

func FormatPairingCode(code string) string { return code[:4] + "-" + code[4:] }

func PairingCodeHash(input string) []byte {
	normalized := strings.NewReplacer("-", "", " ", "", "O", "0", "I", "1", "L", "1").Replace(strings.ToUpper(input))
	sum := sha256.Sum256([]byte(normalized))
	return sum[:]
}

func (d *Device) Pair() error {
	switch d.Status {
	case DevicePending:
		d.Status = DeviceActive
	case DeviceActive:
	case DeviceRetiring, DeviceBlocked:
		return d.refuse()
	}
	d.Version++
	return nil
}

func (d *Device) CanPair() error {
	if d.Status == DevicePending || d.Status == DeviceActive {
		return nil
	}
	return d.refuse()
}
