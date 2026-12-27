package cli

import (
	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/module/cmd"
	"github.com/davidklassen/winch/internal/module/file"
)

// To add a module, import its package and add its Module here.
var modules = []*module.Module{file.Module, cmd.Module}
