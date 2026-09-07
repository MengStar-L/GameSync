package core

import (
	"crypto/aes"
	"crypto/cipher"
	cryptorand "crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"

	"golang.org/x/crypto/argon2"
)

const (
	credentialKDF                        = "argon2id"
	credentialKDFTime                    = uint32(1)
	credentialKDFMemory                  = uint32(64 * 1024)
	credentialKDFThreads                 = uint8(4)
	credentialKeyLength                  = uint32(32)
	credentialSaltLength                 = 16
	credentialNonceLength                = 12
	credentialGCMTagLength               = 16
	credentialMaxBindingLength           = 1024
	credentialMaxEncodedParameterLength  = 64
	credentialMaxEncodedCiphertextLength = 128 * 1024
)

type accountCredentials struct {
	WebdavPassword string `json:"webdavPassword"`
}

type EncryptedCredentialBlob struct {
	Version         int    `json:"version"`
	AccountRevision string `json:"accountRevision,omitempty"`
	BoundAccountID  string `json:"boundAccountId,omitempty"`
	KDF             string `json:"kdf"`
	Salt            string `json:"salt"`
	Nonce           string `json:"nonce"`
	Ciphertext      string `json:"ciphertext"`
}

func EncryptAccountCredentials(account StorageAccount, password string) (EncryptedCredentialBlob, error) {
	if password == "" {
		return EncryptedCredentialBlob{}, errors.New("recovery password is empty")
	}

	salt, err := randomBytes(credentialSaltLength)
	if err != nil {
		return EncryptedCredentialBlob{}, err
	}
	nonce, err := randomBytes(credentialNonceLength)
	if err != nil {
		return EncryptedCredentialBlob{}, err
	}

	key := deriveCredentialKey(password, salt)
	block, err := aes.NewCipher(key)
	if err != nil {
		return EncryptedCredentialBlob{}, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return EncryptedCredentialBlob{}, err
	}

	payload, err := json.Marshal(accountCredentials{
		WebdavPassword: account.WebdavPassword,
	})
	if err != nil {
		return EncryptedCredentialBlob{}, err
	}

	return EncryptedCredentialBlob{
		Version:         1,
		AccountRevision: account.CredentialRevision,
		BoundAccountID:  account.ID,
		KDF:             credentialKDF,
		Salt:            base64.StdEncoding.EncodeToString(salt),
		Nonce:           base64.StdEncoding.EncodeToString(nonce),
		Ciphertext:      base64.StdEncoding.EncodeToString(aead.Seal(nil, nonce, payload, credentialAssociatedData(account.ID, account.CredentialRevision))),
	}, nil
}

func DecryptAccountCredentials(account StorageAccount, blob EncryptedCredentialBlob, password string) (StorageAccount, error) {
	if password == "" {
		return account, errors.New("recovery password is empty")
	}
	if blob.KDF != credentialKDF || blob.Version != 1 {
		return account, errors.New("unsupported credential package")
	}
	if len(blob.AccountRevision) > credentialMaxBindingLength ||
		len(blob.BoundAccountID) > credentialMaxBindingLength ||
		len(blob.Salt) > credentialMaxEncodedParameterLength ||
		len(blob.Nonce) > credentialMaxEncodedParameterLength ||
		len(blob.Ciphertext) > credentialMaxEncodedCiphertextLength {
		return account, errors.New("credential package field is too large")
	}
	if account.CredentialRevision != blob.AccountRevision {
		return account, errors.New("credential package does not match the current account revision")
	}
	boundAccountID := blob.BoundAccountID
	if boundAccountID == "" {
		boundAccountID = account.ID
	}
	if len(boundAccountID) > credentialMaxBindingLength {
		return account, errors.New("credential package account binding is too large")
	}

	salt, err := base64.StdEncoding.DecodeString(blob.Salt)
	if err != nil {
		return account, err
	}
	if len(salt) != credentialSaltLength {
		return account, errors.New("credential package has an invalid salt length")
	}
	nonce, err := base64.StdEncoding.DecodeString(blob.Nonce)
	if err != nil {
		return account, err
	}
	ciphertext, err := base64.StdEncoding.DecodeString(blob.Ciphertext)
	if err != nil {
		return account, err
	}
	if len(nonce) != credentialNonceLength {
		return account, errors.New("credential package has an invalid nonce length")
	}
	if len(ciphertext) < credentialGCMTagLength {
		return account, errors.New("credential package ciphertext is too short")
	}

	key := deriveCredentialKey(password, salt)
	block, err := aes.NewCipher(key)
	if err != nil {
		return account, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return account, err
	}
	plaintext, err := aead.Open(nil, nonce, ciphertext, credentialAssociatedData(boundAccountID, account.CredentialRevision))
	if err != nil {
		return account, err
	}

	var credentials accountCredentials
	if err := json.Unmarshal(plaintext, &credentials); err != nil {
		return account, err
	}
	account.WebdavPassword = credentials.WebdavPassword
	return account, nil
}

func deriveCredentialKey(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, credentialKDFTime, credentialKDFMemory, credentialKDFThreads, credentialKeyLength)
}

func credentialAssociatedData(accountID string, revision string) []byte {
	if revision == "" {
		return []byte(accountID)
	}
	return []byte(accountID + "\n" + revision)
}

func randomBytes(size int) ([]byte, error) {
	buf := make([]byte, size)
	if _, err := io.ReadFull(cryptorand.Reader, buf); err != nil {
		return nil, err
	}
	return buf, nil
}
