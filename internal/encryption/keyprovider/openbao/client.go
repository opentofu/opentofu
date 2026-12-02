// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package openbao

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"

	openbao "github.com/openbao/openbao/api/v2"
)

type client interface {
	WriteWithContext(ctx context.Context, path string, data map[string]interface{}) (*openbao.Secret, error)
}

// service implements missing utility functions from openbao/api such as routing and serialization.
type service struct {
	c           client
	transitPath string
}

type dataKey struct {
	Plaintext  []byte
	Ciphertext []byte
}

func keyVersion(ciphertext []byte) (string, error) {
	// https://openbao.org/docs/secrets/transit/#usage
	// The inclusion of ciphertext in logs should be fine as we use it in the clear already
	parts := strings.SplitN(string(ciphertext), ":", 3)
	if len(parts) != 3 {
		return "", fmt.Errorf(`invalid ciphertext %q, expected format "vault:vN:data`, string(ciphertext))
	}
	if parts[0] != "vault" {
		return "", fmt.Errorf(`invalid ciphertext prefix %q`, parts[0])
	}
	return parts[1], nil
}

func (s service) generateDataKey(ctx context.Context, keyName string, bitSize int, associatedData string) (dataKey, error) {
	path := path.Join(s.transitPath, "datakey/plaintext", url.PathEscape(keyName))

	data := map[string]interface{}{
		"bits": bitSize,
	}

	if associatedData != "" {
		data["associated_data"] = associatedData
	}

	secret, err := s.c.WriteWithContext(ctx, path, data)
	if err != nil {
		return dataKey{}, fmt.Errorf("error sending datakey request to OpenBao: %w", err)
	}

	key := dataKey{}

	key.Ciphertext, err = retrieveCiphertext(secret)
	if err != nil {
		return dataKey{}, err
	}

	key.Plaintext, err = retrievePlaintext(secret)
	if err != nil {
		return dataKey{}, err
	}

	return key, nil
}

func (s service) decryptData(ctx context.Context, keyName string, ciphertext []byte, associatedData string) ([]byte, error) {
	path := path.Join(s.transitPath, "decrypt", url.PathEscape(keyName))

	data := map[string]interface{}{
		"ciphertext": string(ciphertext),
	}

	if associatedData != "" {
		data["associated_data"] = associatedData
	}

	secret, err := s.c.WriteWithContext(ctx, path, data)
	if err != nil {
		return nil, fmt.Errorf("error sending decryption request to OpenBao: %w", err)
	}

	return retrievePlaintext(secret)
}

func retrievePlaintext(s *openbao.Secret) ([]byte, error) {
	base64Plaintext, ok := s.Data["plaintext"].(string)
	if !ok {
		return nil, errors.New("failed to deserialize 'plaintext' (it's either OpenTofu bug or incompatible OpenBao version)")
	}

	plaintext, err := base64.StdEncoding.DecodeString(base64Plaintext)
	if err != nil {
		return nil, fmt.Errorf("base64 decoding 'plaintext' (it's either OpenTofu bug or incompatible OpenBao version): %w", err)
	}

	return plaintext, nil
}

func retrieveCiphertext(s *openbao.Secret) ([]byte, error) {
	ciphertext, ok := s.Data["ciphertext"].(string)
	if !ok {
		return nil, errors.New("failed to deserialize 'ciphertext' (it's either OpenTofu bug or incompatible OpenBao version)")
	}

	return []byte(ciphertext), nil
}
