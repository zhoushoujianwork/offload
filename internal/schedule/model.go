package schedule

import (
	"fmt"
	"unicode"
	"unicode/utf8"
)

// MaxModelIDLen bounds a stored model identifier. Catalog IDs, including backend-qualified ones,
// are far shorter.
const MaxModelIDLen = 200

// ValidateModelID checks the syntax of a task's model identifier without any lookup, so saving a
// schedule never needs the account catalog or a reachable network. It accepts both forms the run
// command takes with -m: a backend-qualified catalog ID and a raw model ID. Whether the ID exists,
// and whether a raw ID is unique across backends, can only be decided when a run starts.
//
// An empty ID means "no model chosen" and is not an error here; callers skip validation for it.
func ValidateModelID(id string) error {
	switch {
	case len(id) > MaxModelIDLen:
		return fmt.Errorf("model ID is longer than %d bytes", MaxModelIDLen)
	case !utf8.ValidString(id):
		return fmt.Errorf("model ID is not valid UTF-8")
	case id != "" && id[0] == '-':
		return fmt.Errorf("model ID %q must not start with '-'", id)
	}
	for _, r := range id {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return fmt.Errorf("model ID %q must not contain whitespace or control characters", id)
		}
	}
	return nil
}
