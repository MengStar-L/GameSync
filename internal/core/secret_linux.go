package core

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Keep the plaintext out of both argv and the filesystem. Reuse a sealed
// value across state flushes, with bounded memory for rotated credentials.
const credentialPrefix = "systemd-user:"

var sealedCredentials = struct {
	sync.Mutex
	entries map[string]string
}{entries: make(map[string]string)}

func linuxCredential(operation, value string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/systemd-creds", "--user", "--name=gamesync-desktop", "--no-ask-password", operation, "-", "-")
	cmd.Stdin = strings.NewReader(value)
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		return "", errors.New("无法使用 systemd 用户凭据，请在本机桌面会话中重试")
	}
	if operation == "encrypt" {
		return string(bytes.TrimSpace(out)), nil
	}
	return string(out), nil
}
func rememberSealed(value, sealed string) {
	sealedCredentials.Lock()
	defer sealedCredentials.Unlock()
	if len(sealedCredentials.entries) >= 32 {
		clear(sealedCredentials.entries)
	}
	sealedCredentials.entries[value] = sealed
}
func protectSecret(value string) (string, error) {
	sealedCredentials.Lock()
	cached := sealedCredentials.entries[value]
	sealedCredentials.Unlock()
	if cached != "" {
		return cached, nil
	}
	sealed, err := linuxCredential("encrypt", value)
	if err != nil {
		return "", err
	}
	plain, err := linuxCredential("decrypt", sealed)
	if err != nil || plain != value {
		return "", errors.New("系统凭据回读校验失败")
	}
	sealed = credentialPrefix + sealed
	rememberSealed(value, sealed)
	return sealed, nil
}
func unprotectSecret(value string) (string, error) {
	sealed, ok := strings.CutPrefix(value, credentialPrefix)
	if !ok {
		return "", errors.New("当前设备无法读取此凭据")
	}
	plain, err := linuxCredential("decrypt", sealed)
	if err == nil {
		rememberSealed(plain, value)
	}
	return plain, err
}
