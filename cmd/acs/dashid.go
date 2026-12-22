package main

import (
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

// Older servers hand out IDs that start with '-', which would be parsed as
// flags. markDashID puts idMark in front of such an ID so that it is parsed as
// an argument, and the root command's PersistentPreRun takes it off again.
// A real argument can't contain a NUL byte.
const idMark = "\x00"

// dashID matches 16 bytes in unpadded base64url, starting with '-'. The last
// character carries only 2 bits, so it is one of four.
var dashID = regexp.MustCompile(`^-[A-Za-z0-9_-]{20}[AQgw]$`)

// idCommands take an ID as their first argument.
var idCommands = []string{"delete", "discard", "read", "reply", "retract"}

func markDashID(root *cobra.Command, args []string) []string {
	cmd, _, err := root.Find(args)
	if err != nil || cmd.Parent() != root || !slices.Contains(idCommands, cmd.Name()) {
		return args
	}
	inCommand := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return args
		case inCommand && dashID.MatchString(a):
			args = slices.Clone(args)
			args[i] = idMark + a
			return args
		case len(a) > 1 && a[0] == '-':
			if takesNextArg(cmd, a) {
				i++
			}
		case !inCommand:
			inCommand = true // the command's name
		default:
			return args // the ID, without a leading '-'
		}
	}
	return args
}

// takesNextArg reports whether flag a, as typed, has its value in the next argument.
func takesNextArg(cmd *cobra.Command, a string) bool {
	cmd.InheritedFlags() // adds the root's flags to cmd.Flags()
	if name, ok := strings.CutPrefix(a, "--"); ok {
		f := cmd.Flags().Lookup(name) // nil for --name=value
		return f != nil && f.NoOptDefVal == ""
	}
	if len(a) != 2 {
		return false
	}
	f := cmd.Flags().ShorthandLookup(a[1:])
	return f != nil && f.NoOptDefVal == ""
}
