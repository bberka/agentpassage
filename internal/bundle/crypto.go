package bundle

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"strings"
)

const (
	headerMagic = "APXBNDL\x00"

	formatVersion uint16 = FormatVersion

	cipherAES256GCM uint16 = 1
	kdfPBKDF2SHA256 uint16 = 1

	saltSize   = 32
	nonceSize  = 12
	gcmTagSize = 16

	// header layout:
	//   magic[8] | version[2] | cipher[2] | kdf[2] | iterations[4] |
	//   salt[32] | nonce[12] | payloadLen[8]
	headerSize = 8 + 2 + 2 + 2 + 4 + saltSize + nonceSize + 8

	defaultIterations = 600_000
	minIterations     = 100_000
	maxIterations     = 5_000_000
)

// Seal encrypts payload with AES-256-GCM using a key derived from passphrase
// with PBKDF2-SHA256.
func Seal(payload []byte, passphrase string) ([]byte, error) {
	return sealWithIterations(payload, passphrase, defaultIterations)
}

// Open decrypts and authenticates a payload produced by Seal.
func Open(data []byte, passphrase string) ([]byte, error) {
	return openWithLimit(data, passphrase, MaxPayloadBytes)
}

func sealWithIterations(payload []byte, passphrase string, iterations int) ([]byte, error) {
	if passphrase == "" {
		return nil, ErrEmptyPassphrase
	}
	if int64(len(payload)) > MaxPayloadBytes-gcmTagSize {
		return nil, ErrPayloadTooLarge
	}
	if iterations < minIterations || iterations > maxIterations {
		return nil, fmt.Errorf("%w: iteration count %d out of range", ErrInvalidBundle, iterations)
	}

	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("generate salt: %w", err)
	}
	nonce := make([]byte, nonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("generate nonce: %w", err)
	}

	header := make([]byte, headerSize)
	copy(header[0:8], headerMagic)
	binary.BigEndian.PutUint16(header[8:10], formatVersion)
	binary.BigEndian.PutUint16(header[10:12], cipherAES256GCM)
	binary.BigEndian.PutUint16(header[12:14], kdfPBKDF2SHA256)
	binary.BigEndian.PutUint32(header[14:18], uint32(iterations))
	copy(header[18:18+saltSize], salt)
	copy(header[18+saltSize:18+saltSize+nonceSize], nonce)
	binary.BigEndian.PutUint64(header[18+saltSize+nonceSize:], uint64(len(payload)+gcmTagSize))

	key, err := deriveKey(passphrase, salt, iterations)
	if err != nil {
		return nil, err
	}
	defer clear(key)

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("create cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create AEAD: %w", err)
	}

	out := make([]byte, headerSize, headerSize+len(payload)+aead.Overhead())
	copy(out, header)
	out = aead.Seal(out, nonce, payload, header)
	return out, nil
}

func openWithLimit(data []byte, passphrase string, maxPayload int64) ([]byte, error) {
	if passphrase == "" {
		return nil, ErrEmptyPassphrase
	}
	if maxPayload < 0 {
		return nil, fmt.Errorf("%w: negative payload limit", ErrInvalidBundle)
	}
	if len(data) < headerSize {
		return nil, fmt.Errorf("%w: truncated header", ErrInvalidBundle)
	}

	header := data[:headerSize]
	if string(header[0:8]) != headerMagic {
		return nil, fmt.Errorf("%w: bad magic", ErrInvalidBundle)
	}
	version := binary.BigEndian.Uint16(header[8:10])
	if version != formatVersion {
		return nil, fmt.Errorf("%w: format version %d", ErrUnsupportedVersion, version)
	}
	if cipherID := binary.BigEndian.Uint16(header[10:12]); cipherID != cipherAES256GCM {
		return nil, fmt.Errorf("%w: unsupported cipher %d", ErrInvalidBundle, cipherID)
	}
	if kdfID := binary.BigEndian.Uint16(header[12:14]); kdfID != kdfPBKDF2SHA256 {
		return nil, fmt.Errorf("%w: unsupported KDF %d", ErrInvalidBundle, kdfID)
	}
	iterations := binary.BigEndian.Uint32(header[14:18])
	if iterations < minIterations || iterations > maxIterations {
		return nil, fmt.Errorf("%w: iteration count %d out of range", ErrInvalidBundle, iterations)
	}
	salt := header[18 : 18+saltSize]
	nonce := header[18+saltSize : 18+saltSize+nonceSize]
	payloadLen := binary.BigEndian.Uint64(header[18+saltSize+nonceSize:])

	if payloadLen > uint64(maxPayload) {
		return nil, fmt.Errorf("%w: payload length %d exceeds limit %d", ErrPayloadTooLarge, payloadLen, maxPayload)
	}
	ciphertext := data[headerSize:]
	if uint64(len(ciphertext)) != payloadLen {
		return nil, fmt.Errorf("%w: payload length mismatch", ErrInvalidBundle)
	}

	key, err := deriveKey(passphrase, salt, int(iterations))
	if err != nil {
		return nil, err
	}
	defer clear(key)

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("create cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create AEAD: %w", err)
	}

	plaintext, err := aead.Open(nil, nonce, ciphertext, header)
	if err != nil {
		return nil, ErrWrongPassphrase
	}
	return plaintext, nil
}

func deriveKey(passphrase string, salt []byte, iterations int) ([]byte, error) {
	key, err := pbkdf2.Key(sha256.New, passphrase, salt, iterations, 32)
	if err != nil {
		return nil, fmt.Errorf("derive key: %w", err)
	}
	return key, nil
}

// ReadPassphraseFromEnv reads a passphrase from envVar, trimming trailing line
// endings. An empty value returns ErrEmptyPassphrase.
func ReadPassphraseFromEnv(envVar string) (string, error) {
	v, ok := os.LookupEnv(envVar)
	if !ok {
		return "", ErrEmptyPassphrase
	}
	v = strings.TrimRight(v, "\r\n")
	if v == "" {
		return "", ErrEmptyPassphrase
	}
	return v, nil
}

// ReadPassphraseFromFile reads a passphrase from path, trimming trailing line
// endings. An empty file returns ErrEmptyPassphrase.
func ReadPassphraseFromFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read passphrase file: %w", err)
	}
	v := strings.TrimRight(string(data), "\r\n")
	if v == "" {
		return "", ErrEmptyPassphrase
	}
	return v, nil
}
