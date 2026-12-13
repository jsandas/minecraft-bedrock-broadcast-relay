// Package nethernet implements the minimal NetherNet LAN discovery packet codec
// needed by the relay (request/response/message packets on UDP 7551).
// The wire format is based on https://github.com/df-mc/nethernet-spec and the
// reference implementation in https://github.com/df-mc/go-nethernet.
package nethernet

import (
	"bytes"
	"crypto/aes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
)

// DefaultPort is the UDP port used for LAN discovery.
const DefaultPort = 7551

// Discovery packet IDs.
const (
	IDRequest  uint16 = 0
	IDResponse uint16 = 1
	IDMessage  uint16 = 2
	IDReliable uint16 = 3
	IDAck      uint16 = 4
)

const (
	checksumLen = sha256.Size
	headerLen   = 2 + 8 + 8 // packet ID, sender ID, version/padding
	maxLen      = 1<<16 - 1
)

// key is the AES-256/HMAC key shared by all clients: SHA-256 of 0xdeadbeef (uint64, little endian).
var key = sha256.Sum256(binary.LittleEndian.AppendUint64(nil, 0xdeadbeef))

// Packet is a decoded discovery packet.
type Packet struct {
	ID       uint16
	SenderID uint64
	Version  uint64

	// ApplicationData is the decoded ServerData blob (IDResponse only).
	ApplicationData []byte

	// RecipientID and Data are set for IDMessage only.
	RecipientID uint64
	Data        string

	// ReliableID, Nonce and Sequence are set for IDReliable and IDAck.
	ReliableID uint64
	Nonce      uint64
	Sequence   uint64
}

// Marshal encodes and encrypts p. The checksum is an HMAC-SHA256 over the plaintext payload.
func Marshal(p *Packet) []byte {
	body := &bytes.Buffer{}
	_ = binary.Write(body, binary.LittleEndian, p.ID)
	_ = binary.Write(body, binary.LittleEndian, p.SenderID)
	_ = binary.Write(body, binary.LittleEndian, p.Version)

	switch p.ID {
	case IDResponse:
		enc := hex.EncodeToString(p.ApplicationData)
		_ = binary.Write(body, binary.LittleEndian, uint32(len(enc))) //nolint:gosec // bounded by UDP size
		body.WriteString(enc)
	case IDMessage:
		_ = binary.Write(body, binary.LittleEndian, p.RecipientID)
		_ = binary.Write(body, binary.LittleEndian, uint32(len(p.Data))) //nolint:gosec // bounded by UDP size
		body.WriteString(p.Data)
	case IDReliable:
		_ = binary.Write(body, binary.LittleEndian, p.ReliableID)
		_ = binary.Write(body, binary.LittleEndian, p.Nonce)
		_ = binary.Write(body, binary.LittleEndian, p.Sequence)
		body.Write(marshalPayload(&Packet{
			ID:          IDMessage,
			SenderID:    p.SenderID,
			Version:     p.Version,
			RecipientID: p.RecipientID,
			Data:        p.Data,
		}))
	case IDAck:
		_ = binary.Write(body, binary.LittleEndian, p.ReliableID)
		_ = binary.Write(body, binary.LittleEndian, p.Nonce)
		_ = binary.Write(body, binary.LittleEndian, p.Sequence)
	}

	// The length prefix counts the whole decrypted payload, including itself.
	payload := binary.LittleEndian.AppendUint16(nil, uint16(body.Len()+2)) //nolint:gosec // bounded by UDP size
	payload = append(payload, body.Bytes()...)

	mac := hmac.New(sha256.New, key[:])
	mac.Write(payload)
	return append(mac.Sum(nil), encryptECB(payload)...)
}

// Unmarshal verifies, decrypts and decodes a discovery packet.
func Unmarshal(b []byte) (*Packet, error) {
	if len(b) < checksumLen+aes.BlockSize {
		return nil, errors.New("packet too short")
	}
	payload, err := decryptECB(b[checksumLen:])
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, key[:])
	mac.Write(payload)
	if !hmac.Equal(mac.Sum(nil), b[:checksumLen]) {
		return nil, errors.New("checksum mismatch")
	}
	if len(payload) < 2+headerLen {
		return nil, errors.New("payload too short")
	}
	r := payload[2:] // skip length prefix

	p := &Packet{
		ID:       binary.LittleEndian.Uint16(r[0:2]),
		SenderID: binary.LittleEndian.Uint64(r[2:10]),
		Version:  binary.LittleEndian.Uint64(r[10:18]),
	}
	r = r[headerLen:]

	switch p.ID {
	case IDRequest:
	case IDResponse:
		raw, err := readBlob(&r)
		if err != nil {
			return nil, fmt.Errorf("response: %w", err)
		}
		p.ApplicationData = make([]byte, hex.DecodedLen(len(raw)))
		if _, err := hex.Decode(p.ApplicationData, raw); err != nil {
			return nil, fmt.Errorf("response: decode application data: %w", err)
		}
	case IDMessage:
		if len(r) < 8 {
			return nil, errors.New("message: short")
		}
		p.RecipientID = binary.LittleEndian.Uint64(r[:8])
		r = r[8:]
		raw, err := readBlob(&r)
		if err != nil {
			return nil, fmt.Errorf("message: %w", err)
		}
		// Vanilla may write more data than the length prefix declares, with the
		// rest of the signal continuing right after the declared range.
		p.Data = string(raw) + string(r)
	case IDReliable:
		if len(r) < 24 {
			return nil, errors.New("reliable: short")
		}
		p.ReliableID = binary.LittleEndian.Uint64(r[:8])
		p.Nonce = binary.LittleEndian.Uint64(r[8:16])
		p.Sequence = binary.LittleEndian.Uint64(r[16:24])
		r = r[24:]

		nested, err := readPayload(r)
		if err != nil {
			return nil, fmt.Errorf("reliable: nested packet: %w", err)
		}
		if nested.ID != IDMessage {
			return nil, fmt.Errorf("reliable: unexpected nested packet ID %d", nested.ID)
		}
		p.RecipientID = nested.RecipientID
		p.Data = nested.Data
		p.SenderID = nested.SenderID
		p.Version = nested.Version
	case IDAck:
		if len(r) < 24 {
			return nil, errors.New("acknowledgement: short")
		}
		p.ReliableID = binary.LittleEndian.Uint64(r[:8])
		p.Nonce = binary.LittleEndian.Uint64(r[8:16])
		p.Sequence = binary.LittleEndian.Uint64(r[16:24])
	default:
		return nil, fmt.Errorf("unknown packet ID %d", p.ID)
	}
	return p, nil
}

// marshalPayload encodes a packet without encryption, including nested payloads.
func marshalPayload(p *Packet) []byte {
	body := &bytes.Buffer{}
	_ = binary.Write(body, binary.LittleEndian, p.ID)
	_ = binary.Write(body, binary.LittleEndian, p.SenderID)
	_ = binary.Write(body, binary.LittleEndian, p.Version)

	switch p.ID {
	case IDMessage:
		_ = binary.Write(body, binary.LittleEndian, p.RecipientID)
		declared := len(p.Data)
		if declared > 1140 {
			declared = 1140
		}
		_ = binary.Write(body, binary.LittleEndian, uint32(declared)) //nolint:gosec // bounded by UDP size
		body.WriteString(p.Data)
	}

	length := body.Len() + 2
	if p.ID == IDMessage {
		length = 32
		declared := len(p.Data)
		if declared > 1140 {
			declared = 1140
		}
		length += declared
	}
	return append(binary.LittleEndian.AppendUint16(nil, uint16(length)), body.Bytes()...)
}

// readPayload decodes the length-prefixed header and body of a nested packet.
func readPayload(payload []byte) (*Packet, error) {
	if len(payload) < 2 {
		return nil, errors.New("short payload")
	}
	declared := int(binary.LittleEndian.Uint16(payload[:2]))
	if len(payload) < declared {
		return nil, fmt.Errorf("payload length %d is less than declared %d", len(payload), declared)
	}
	r := payload[2:]
	if len(r) < headerLen {
		return nil, errors.New("payload: short header")
	}
	p := &Packet{
		ID:       binary.LittleEndian.Uint16(r[:2]),
		SenderID: binary.LittleEndian.Uint64(r[2:10]),
		Version:  binary.LittleEndian.Uint64(r[10:18]),
	}
	r = r[headerLen:]
	if p.ID != IDMessage {
		return nil, fmt.Errorf("unexpected nested packet ID %d", p.ID)
	}
	if len(r) < 8 {
		return nil, errors.New("nested message: short")
	}
	p.RecipientID = binary.LittleEndian.Uint64(r[:8])
	r = r[8:]
	raw, err := readBlob(&r)
	if err != nil {
		return nil, fmt.Errorf("nested message: %w", err)
	}
	p.Data = string(raw) + string(r)
	return p, nil
}

// readBlob reads a uint32 length-prefixed byte slice and advances r.
func readBlob(r *[]byte) ([]byte, error) {
	if len(*r) < 4 {
		return nil, errors.New("short length")
	}
	n := binary.LittleEndian.Uint32(*r)
	if n > maxLen || int(n) > len(*r)-4 {
		return nil, fmt.Errorf("invalid length %d", n)
	}
	b := (*r)[4 : 4+n]
	*r = (*r)[4+n:]
	return b, nil
}

// encryptECB encrypts src with AES-ECB and PKCS#7 padding.
func encryptECB(src []byte) []byte {
	block, _ := aes.NewCipher(key[:])
	pad := aes.BlockSize - len(src)%aes.BlockSize
	src = append(append([]byte(nil), src...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	dst := make([]byte, len(src))
	for i := 0; i < len(src); i += aes.BlockSize {
		block.Encrypt(dst[i:i+aes.BlockSize], src[i:i+aes.BlockSize])
	}
	return dst
}

// decryptECB decrypts src with AES-ECB and strips PKCS#7 padding.
func decryptECB(src []byte) ([]byte, error) {
	if len(src) == 0 || len(src)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("invalid ciphertext length %d", len(src))
	}
	block, _ := aes.NewCipher(key[:])
	dst := make([]byte, len(src))
	for i := 0; i < len(src); i += aes.BlockSize {
		block.Decrypt(dst[i:i+aes.BlockSize], src[i:i+aes.BlockSize])
	}
	pad := int(dst[len(dst)-1])
	if pad == 0 || pad > aes.BlockSize || pad > len(dst) {
		return nil, errors.New("invalid padding")
	}
	return dst[:len(dst)-pad], nil
}
