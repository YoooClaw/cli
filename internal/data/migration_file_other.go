//go:build !linux && !darwin

package data

import "os"

func migrationFileID(os.FileInfo) fileIdentity            { return fileIdentity{} }
func exclusiveFile(os.FileInfo) bool                      { return false }
func moveRecord(*os.File, string, *os.File, string) error { return os.ErrInvalid }
