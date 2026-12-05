package tlsca

import (
	"crypto/x509"
	"fmt"
	"net/url"
	"strings"
)

// Cap identifies a capability granted to a TCP + mTLS client certificate.
type Cap string

const (
	// CapRead grants read-only inspection of daemon info, projects, sessions,
	// snapshots, settings, and event streams.
	CapRead Cap = "read"
	// CapPrompt grants CapRead plus interactive prompting, session lifecycle
	// (default approval mode on local workspaces), ask-interaction answers,
	// model/mode switching, and safe session-local slash operations.
	CapPrompt Cap = "prompt"
	// CapApprove grants CapPrompt plus confirmation decisions, yolo mode,
	// non-default approval modes, and brain-remote host access.
	CapApprove Cap = "approve"
	// CapAdmin grants CapPrompt plus configuration mutations (settings, MCP,
	// providers, secrets, custom prompts, remotes, hooks), daemon shutdown, and
	// arbitrary slash operations.
	CapAdmin Cap = "admin"

	// CapURIPrefix prefixes capability URI SANs embedded in client certificates.
	CapURIPrefix = "sagittarius:cap:"
)

// canonicalCapOrder defines the deterministic display and serialization order
// for capabilities.
var canonicalCapOrder = []Cap{CapRead, CapPrompt, CapApprove, CapAdmin}

// AllCaps returns all supported capabilities in canonical order.
func AllCaps() []Cap {
	out := make([]Cap, len(canonicalCapOrder))
	copy(out, canonicalCapOrder)
	return out
}

// ParseCap validates and normalizes a single capability name.
func ParseCap(raw string) (Cap, error) {
	switch Cap(strings.ToLower(strings.TrimSpace(raw))) {
	case CapRead:
		return CapRead, nil
	case CapPrompt:
		return CapPrompt, nil
	case CapApprove:
		return CapApprove, nil
	case CapAdmin:
		return CapAdmin, nil
	default:
		return "", fmt.Errorf("tlsca: unknown capability %q (valid: read, prompt, approve, admin)", raw)
	}
}

// ParseCaps parses a slice of capability tokens (each element may itself be
// comma-separated), validates every token, expands implied capabilities, and
// returns them in canonical order.
func ParseCaps(raw []string) ([]Cap, error) {
	var parsed []Cap
	for _, item := range raw {
		for _, part := range strings.Split(item, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			c, err := ParseCap(part)
			if err != nil {
				return nil, err
			}
			parsed = append(parsed, c)
		}
	}
	if len(parsed) == 0 {
		return nil, fmt.Errorf("tlsca: at least one capability is required")
	}
	return ExpandCaps(parsed), nil
}

// ExpandCaps returns the deduplicated canonical set of capabilities including
// implied capabilities: approve and admin imply prompt, and prompt implies read.
func ExpandCaps(caps []Cap) []Cap {
	set := make(map[Cap]bool, len(canonicalCapOrder))
	for _, c := range caps {
		switch c {
		case CapRead:
			set[CapRead] = true
		case CapPrompt:
			set[CapRead] = true
			set[CapPrompt] = true
		case CapApprove:
			set[CapRead] = true
			set[CapPrompt] = true
			set[CapApprove] = true
		case CapAdmin:
			set[CapRead] = true
			set[CapPrompt] = true
			set[CapAdmin] = true
		}
	}
	return orderCaps(set)
}

// IntersectCaps computes the effective capability set as the intersection of a
// and b after applying capability implications to both inputs. Because a client
// cannot exceed either its signed certificate or its live registry entry,
// downgrading in the registry takes effect immediately without re-issuing.
func IntersectCaps(a, b []Cap) []Cap {
	expA := ExpandCaps(a)
	expB := ExpandCaps(b)
	inB := make(map[Cap]bool, len(expB))
	for _, c := range expB {
		inB[c] = true
	}
	set := make(map[Cap]bool, len(expA))
	for _, c := range expA {
		if inB[c] {
			set[c] = true
		}
	}
	return orderCaps(set)
}

// HasCap reports whether caps (after implication expansion) satisfies need.
func HasCap(caps []Cap, need Cap) bool {
	for _, c := range ExpandCaps(caps) {
		if c == need {
			return true
		}
	}
	return false
}

// CapStrings converts capabilities to their string wire representation.
func CapStrings(caps []Cap) []string {
	if len(caps) == 0 {
		return nil
	}
	out := make([]string, len(caps))
	for i, c := range caps {
		out[i] = string(c)
	}
	return out
}

// EncodeCapURIs converts caps into URI SANs of the form "sagittarius:cap:<cap>".
func EncodeCapURIs(caps []Cap) []*url.URL {
	expanded := ExpandCaps(caps)
	uris := make([]*url.URL, 0, len(expanded))
	for _, c := range expanded {
		uris = append(uris, &url.URL{
			Scheme: "sagittarius",
			Opaque: "cap:" + string(c),
		})
	}
	return uris
}

// ExtractCertCaps extracts and expands recognized capability URI SANs from cert.
// Certificates without recognized capability URIs return nil (fail-closed).
func ExtractCertCaps(cert *x509.Certificate) []Cap {
	if cert == nil {
		return nil
	}
	var found []Cap
	for _, u := range cert.URIs {
		if u == nil {
			continue
		}
		raw := u.String()
		if !strings.HasPrefix(raw, CapURIPrefix) {
			continue
		}
		c, err := ParseCap(strings.TrimPrefix(raw, CapURIPrefix))
		if err != nil {
			continue
		}
		found = append(found, c)
	}
	if len(found) == 0 {
		return nil
	}
	return ExpandCaps(found)
}

func orderCaps(set map[Cap]bool) []Cap {
	if len(set) == 0 {
		return nil
	}
	out := make([]Cap, 0, len(set))
	for _, c := range canonicalCapOrder {
		if set[c] {
			out = append(out, c)
		}
	}
	return out
}
