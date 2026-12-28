// Package pluginid defines canonical plugin identifiers and their on-disk
// locations under the loomos plugin store.
package pluginid

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Kind distinguishes core, local-development and remote git plugins.
type Kind string

// Plugin identifier kinds.
const (
	KindCore   Kind = "core"
	KindLocal  Kind = "local"
	KindRemote Kind = "remote"
)

// CoreNamespace is reserved for plugins shipped with loomos.
const CoreNamespace = "loomos"

// LocalNamespace holds plugins installed from a local filesystem path.
const LocalNamespace = "local"

// ID is a canonical loomos plugin identifier.
//
// Remote IDs use host/org/name (for example github.com/acme/weather).
// Local IDs use local/name. Core IDs use loomos/name.
type ID struct {
	Kind Kind
	Host string
	Org  string
	Name string
}

// String returns the canonical textual ID.
func (id ID) String() string {
	switch id.Kind {
	case KindCore:
		return CoreNamespace + "/" + id.Name
	case KindLocal:
		return LocalNamespace + "/" + id.Name
	case KindRemote:
		return id.Host + "/" + id.Org + "/" + id.Name
	default:
		return ""
	}
}

// RelPath returns the ID as a relative filesystem path inside the plugin store.
func (id ID) RelPath() string {
	switch id.Kind {
	case KindCore:
		return filepath.FromSlash(id.String())
	case KindLocal:
		return filepath.Join(LocalNamespace, id.Name)
	case KindRemote:
		return filepath.Join(id.Host, id.Org, id.Name)
	default:
		return ""
	}
}

// Parse parses and validates a canonical plugin ID.
func Parse(s string) (ID, error) {
	s = strings.TrimSpace(s)
	parts := strings.Split(s, "/")
	for _, p := range parts {
		if !validSegment(p) {
			return ID{}, fmt.Errorf("invalid plugin id %q: segment %q is not allowed", s, p)
		}
	}
	switch len(parts) {
	case 2:
		switch parts[0] {
		case CoreNamespace:
			return ID{Kind: KindCore, Name: parts[1]}, nil
		case LocalNamespace:
			return ID{Kind: KindLocal, Name: parts[1]}, nil
		default:
			return ID{}, fmt.Errorf("invalid plugin id %q: expected host/org/name, local/name or loomos/name", s)
		}
	case 3:
		if parts[0] == CoreNamespace || parts[0] == LocalNamespace {
			return ID{}, fmt.Errorf("invalid plugin id %q: %q is a reserved host", s, parts[0])
		}
		if !strings.Contains(parts[0], ".") {
			return ID{}, fmt.Errorf("invalid plugin id %q: host %q must be a domain name", s, parts[0])
		}
		return ID{Kind: KindRemote, Host: parts[0], Org: parts[1], Name: parts[2]}, nil
	default:
		return ID{}, fmt.Errorf("invalid plugin id %q: expected host/org/name, local/name or loomos/name", s)
	}
}

// Core returns the canonical ID of a built-in core plugin.
func Core(name string) ID {
	return ID{Kind: KindCore, Name: name}
}

// Local returns the canonical ID of a locally installed plugin.
func Local(name string) ID {
	return ID{Kind: KindLocal, Name: name}
}

// Remote returns the canonical ID of a git-installed plugin.
func Remote(host, org, name string) ID {
	return ID{Kind: KindRemote, Host: host, Org: org, Name: name}
}

// ValidateName validates an unqualified plugin name.
func ValidateName(name string) error {
	if !validSegment(name) {
		return fmt.Errorf("invalid plugin name %q: use lowercase letters, digits, '.', '_' or '-'", name)
	}
	return nil
}

// ValidateInstallID rejects core/reserved IDs and validates an installable ID.
func ValidateInstallID(id ID) error {
	if id.Kind == KindCore {
		return fmt.Errorf("plugin id %q: the %q namespace is reserved for core plugins", id.String(), CoreNamespace)
	}
	if err := ValidateName(id.Name); err != nil {
		return err
	}
	if id.Kind == KindRemote {
		if err := ValidateName(id.Host); err != nil {
			return fmt.Errorf("invalid host %q: %w", id.Host, err)
		}
		if err := ValidateName(id.Org); err != nil {
			return fmt.Errorf("invalid org %q: %w", id.Org, err)
		}
	}
	return nil
}

func validSegment(s string) bool {
	if s == "" || len(s) > 100 {
		return false
	}
	if s == "." || s == ".." {
		return false
	}
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '.' || r == '_' || r == '-':
		default:
			return false
		}
		if i == 0 && (r == '.' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}
