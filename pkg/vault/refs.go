package vault

import (
	"context"
	"fmt"
	"strings"
)

// RefPrefix introduces a secret reference inside a configuration value.
const RefPrefix = "vault:"

// ResolveRefs replaces every `vault:` reference in value with the secret it
// points at, using r. Two forms are understood:
//
//	vault:path/to/secret#field   explicit: everything before '#' is the path
//	vault:secret/field           shorthand: first segment is the path, the rest is the field
//	vault:secret                 the field defaults to "value"
//
// A reference ends at whitespace or a quote. Text around references is kept, so
// "https://rpc.example/v2/vault:rpc#key" becomes "https://rpc.example/v2/<key>".
// Resolved values are inserted verbatim and are not scanned again, so a secret
// that happens to contain "vault:" cannot trigger further lookups.
func ResolveRefs(ctx context.Context, r Reader, value string) (string, error) {
	var out strings.Builder
	rest := value
	for {
		idx := strings.Index(rest, RefPrefix)
		if idx == -1 {
			out.WriteString(rest)
			return out.String(), nil
		}
		out.WriteString(rest[:idx])
		rest = rest[idx+len(RefPrefix):]

		end := strings.IndexAny(rest, " \t\r\n\"'")
		if end == -1 {
			end = len(rest)
		}
		ref := rest[:end]
		rest = rest[end:]

		path, key := splitRef(ref)
		if path == "" {
			return "", fmt.Errorf("empty vault reference in %q", redactRefContext(value))
		}
		secret, err := r.GetSecretValue(ctx, path, key)
		if err != nil {
			return "", fmt.Errorf("resolve vault:%s: %w", ref, err)
		}
		out.WriteString(secret)
	}
}

// splitRef parses the part of a reference after "vault:".
func splitRef(ref string) (path, key string) {
	if p, k, ok := strings.Cut(ref, "#"); ok {
		return strings.Trim(p, "/"), k
	}
	path, key, ok := strings.Cut(ref, "/")
	if !ok {
		return ref, "value"
	}
	if key == "" {
		key = "value"
	}
	return path, key
}

// redactRefContext keeps error messages free of surrounding secrets.
func redactRefContext(string) string { return "<value>" }
