package clientops

import (
	"errors"
	"os"
	"path/filepath"
)

// assistantConfiguredMarker is written into a computer's client configuration
// directory after an AI tool has been configured. It contains no credential.
const assistantConfiguredMarker = "assistant.configured"

// AssistantConfigured reports whether an AI tool has been configured for the
// named computer. A missing marker is not an error.
func AssistantConfigured(instance string) (bool, error) {
	directory, _, _, _, err := CachePathsFor(instance)
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(filepath.Join(directory, assistantConfiguredMarker)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// MarkAssistantConfigured writes the marker for the named computer. It
// deliberately stores no token and never changes existing credentials.
func MarkAssistantConfigured(instance string) error {
	directory, _, _, _, err := CachePathsFor(instance)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	path := filepath.Join(directory, assistantConfiguredMarker)
	return writePrivateFile(path, []byte("configured\n"))
}
