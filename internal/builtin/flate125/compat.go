// Package flate provides the Go 1.25 DEFLATE writer for Terraform 1.15 gzip values.
package flate

import "compress/flate"

// Shared definitions from inflate.go. The reader itself is unnecessary.
const maxNumLit = 286

type InternalError = flate.InternalError
