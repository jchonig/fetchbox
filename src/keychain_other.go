//go:build !darwin

package main

import (
	"errors"
	"fmt"
	"os"
)

// getSecret returns the value of the env var named by envKey.
// Keychain is not supported on non-darwin platforms.
func getSecret(envKey, service, account string) (string, error) {
	if envKey != "" {
		if val := os.Getenv(envKey); val != "" {
			return val, nil
		}
	}
	return "", fmt.Errorf("secret %s/%s not found: set env var %q", service, account, envKey)
}

// storeSecret is unsupported without a Keychain; callers print the secret
// for the user to put in the environment instead.
func storeSecret(service, account, val string) error {
	return errors.New("no Keychain on this platform")
}

// openURL is a no-op: the URL is printed for the user to open.
func openURL(string) {}
