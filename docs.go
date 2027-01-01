// Package tfck embeds the documentation shipped with the binary.
package tfck

import "embed"

// Docs contains the user documentation of this version.
//
//go:embed README.md docs/rules.md docs/codes.md docs/nullability.md docs/query.md internal/lsp/README.md internal/provider/README.md
var Docs embed.FS

// Skill tells coding agents how to work with this version.
//
//go:embed skills/tfck/SKILL.md
var Skill string
