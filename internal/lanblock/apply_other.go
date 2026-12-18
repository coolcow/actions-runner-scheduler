//go:build !linux

package lanblock

import "errors"

// Apply needs Linux: runners without LAN are containers on a Linux node.
func Apply([]Route) error { return errors.New("keeping runners out of the LAN needs a Linux node") }
