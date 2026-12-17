//go:build windows

package config

import "os"

// Windows file modes do not express per-user access; access control lists do.
// The deployment guide covers restricting them with icacls.
func insecurePerm(os.FileInfo) bool { return false }
