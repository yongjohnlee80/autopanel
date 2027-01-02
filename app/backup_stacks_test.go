package app

import (
	"github.com/yongjohnlee80/autopanel/core/backup"
	"github.com/yongjohnlee80/autopanel/core/services"
)

// What a backup asks of the stacks is what services answers.
var _ backup.Stacks = services.Halts{}
