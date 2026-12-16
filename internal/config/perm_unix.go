//go:build !windows

package config

import "os"

// A secret may be readable by its owner and its group (container platforms
// mount secrets group-readable for the workload's group), never by others.
func insecurePerm(st os.FileInfo) bool { return st.Mode().Perm()&0o007 != 0 }
