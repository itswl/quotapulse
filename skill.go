// Package quotapulse holds what the binary serves straight from the
// repository: the agent skill under .agents/skills, which the MCP server
// offers to clients that speak the Skills extension.
//
// The skill has one source. Agents working in this repository read
// .agents/skills/quotapulse/SKILL.md from disk, the skill loaders that look
// in .agents/skills find it there, and the binary embeds the same directory.
// A test in internal/mcp fails if what is served differs from the files.
package quotapulse

import (
	"embed"
	"io/fs"
)

//go:embed .agents/skills/quotapulse
var skill embed.FS

// Skill is the agent skill's directory: SKILL.md and its references.
func Skill() fs.FS {
	sub, err := fs.Sub(skill, ".agents/skills/quotapulse")
	if err != nil {
		panic(err) // unreachable: the directory is embedded
	}
	return sub
}
