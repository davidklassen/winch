package cli

import (
	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/module/cmd"
	"github.com/davidklassen/winch/internal/module/file"
)

// Adding a module adds its package and its entry here.
var modules = []*module.Module{file.Module, cmd.Module}
