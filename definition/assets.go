package definition

import "embed"

//go:embed workflow.json roles.json prompts/*.md schemas/*.json
var Files embed.FS
