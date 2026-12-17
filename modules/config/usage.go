package config

import (
	"fmt"
	"strings"
)

// usage describes every setting, one line each: how each origin names it, its type, whether it is
// required, its default and its example.
func (l *loader) usage() string {
	var b strings.Builder
	b.WriteString("config: the settings (a flag beats the environment, which beats a file, which beats the default)")
	for _, f := range l.leaves {
		var ways []string
		if f.flag != "" && !f.cplx {
			ways = append(ways, "-"+f.flag)
		}
		if f.env != "" && !f.cplx {
			ways = append(ways, f.env)
			if f.secret && l.src.SecretFiles != nil && !l.declared(f.env+"_FILE") {
				ways = append(ways, f.env+"_FILE")
			}
		}
		if len(l.src.Files) > 0 {
			ways = append(ways, fmt.Sprintf("%q in a file", f.fkey))
		}
		typ := f.lf.descOf(f)
		switch {
		case f.hasDef && f.secret:
			typ += ", default [secret]"
		case f.hasDef:
			typ += ", default " + f.def
		case f.opt:
			typ += ", optional"
		default:
			typ += ", required"
		}
		if f.deprec {
			typ += ", deprecated"
		}
		line := fmt.Sprintf("\n  %s: %s (%s)", f.key, strings.Join(ways, ", "), typ)
		if f.rules.HasExample && !f.secret {
			line += " e.g. " + f.rules.Example
		}
		if f.desc != "" {
			line += "\n      " + strings.ReplaceAll(strings.TrimSpace(f.desc), "\n", "\n      ")
		}
		b.WriteString(line)
	}
	return b.String()
}

func (lf *leaf) descOf(f *field) string {
	switch {
	case f.cplx:
		return "map or list of structs, from a file only"
	case lf == nil:
		return "value"
	case f.list:
		return "list of " + lf.desc
	}
	return lf.desc
}
