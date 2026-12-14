package config

import (
	"cmp"
	"os"
)

func init() { StateDir = cmp.Or(os.Getenv("SystemDrive"), "C:") + `\arsch` }
