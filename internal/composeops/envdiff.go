package composeops

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/dotenv"
)

// parseEnvFile reads .env content without looking anything up in the
// environment of the process.
func parseEnvFile(content []byte) (map[string]string, error) {
	return dotenv.UnmarshalBytesWithLookup(content, func(string) (string, bool) { return "", false })
}

// describeEnvChange names the variables that differ between the .env file on
// the host and the spec. The result is not sensitive and the provider cannot
// tell which values are, so it never contains a value or a parser error.
// Names that only the host has are counted: they can be part of a value after
// a broken edit.
func describeEnvChange(path string, onHost []byte, desired map[string]string) string {
	host, err := parseEnvFile(onHost)
	if err != nil {
		return fmt.Sprintf("%s was modified (cannot be parsed)", path)
	}

	var changed, removed []string
	for _, key := range slices.Sorted(maps.Keys(desired)) {
		value, ok := host[key]
		switch {
		case !ok:
			removed = append(removed, key)
		case value != desired[key]:
			changed = append(changed, key)
		}
	}
	unknown := 0
	for key := range host {
		if _, ok := desired[key]; !ok {
			unknown++
		}
	}

	var details []string
	if len(changed) > 0 {
		details = append(details, "changed: "+strings.Join(changed, ", "))
	}
	if len(removed) > 0 {
		details = append(details, "removed: "+strings.Join(removed, ", "))
	}
	if unknown > 0 {
		details = append(details, fmt.Sprintf("%d variable%s not in the configuration", unknown, plural(unknown)))
	}
	if len(details) == 0 {
		details = append(details, "same values")
	}
	return fmt.Sprintf("%s was modified (%s)", path, strings.Join(details, "; "))
}
