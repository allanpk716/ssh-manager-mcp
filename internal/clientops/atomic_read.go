package clientops

import (
	"os"
	"time"
)

const atomicReadRetryLimit = time.Second
const atomicReadRetryDelay = 10 * time.Millisecond

// readAtomicallyReplacedFile reads a file that another process may replace with
// an atomic rename. On Windows that replacement can briefly make an open fail
// with a sharing conflict; the small retry below turns that into a normal,
// successful read without hiding any other error.
func readAtomicallyReplacedFile(path string) ([]byte, error) {
	return readFileWithTransientRetry(os.ReadFile, path, isTransientWindowsReadError)
}

// readFileWithTransientRetry keeps the error classifier injectable so tests on
// non-Windows systems can exercise the retry schedule.
func readFileWithTransientRetry(
	read func(string) ([]byte, error),
	path string,
	transient func(error) bool,
) ([]byte, error) {
	deadline := time.Now().Add(atomicReadRetryLimit)
	for attempt := 0; ; attempt++ {
		blob, err := read(path)
		if err == nil {
			return blob, nil
		}
		if !transient(err) {
			return nil, err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, err
		}
		delay := atomicReadRetryDelay << min(attempt, 4)
		if delay > 100*time.Millisecond {
			delay = 100 * time.Millisecond
		}
		if delay > remaining {
			delay = remaining
		}
		time.Sleep(delay)
	}
}
