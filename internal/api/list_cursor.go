// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"strings"

	"github.com/shukiv/selfcloud/internal/apierr"
)

const listCursorLabel = "selfcloud list cursor v1"

var listCursorBad = apierr.New(apierr.InvalidRequest, "the cursor is not valid")

func (s *Server) listCursorAEAD() (cipher.AEAD, error) {
	key, err := hkdf.Key(sha256.New, s.links.current, nil, listCursorLabel, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func listCursorAAD(list, scope string) []byte {
	return []byte(strings.Join([]string{list, scope}, "\x00"))
}

func (s *Server) sealListCursor(list, scope, plain string) (string, error) {
	aead, err := s.listCursorAEAD()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := aead.Seal(nonce, nonce, []byte(plain), listCursorAAD(list, scope))
	return "l1_" + base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (s *Server) openListCursor(list, scope, tok string) (string, error) {
	aead, err := s.listCursorAEAD()
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(tok, "l1_") {
		return "", listCursorBad
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(tok, "l1_"))
	if err != nil || len(raw) < aead.NonceSize() {
		return "", listCursorBad
	}
	plain, err := aead.Open(nil, raw[:aead.NonceSize()], raw[aead.NonceSize():], listCursorAAD(list, scope))
	if err != nil {
		return "", listCursorBad
	}
	return string(plain), nil
}
