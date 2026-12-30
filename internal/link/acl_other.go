//go:build !darwin

package link

import "os"

// On Linux the permission bits already include the ACL mask. On Windows the
// installer sets the ACL.
func sharedByACL(*os.File) (bool, error) { return false, nil }
