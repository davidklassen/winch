package cli

import (
	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/module/cmd"
	"github.com/davidklassen/winch/internal/module/file"
	"github.com/davidklassen/winch/internal/module/line"
)

// Adding a module adds its package and its entry here.
var modules = []*module.Module{file.Module, line.Module, cmd.Module}
