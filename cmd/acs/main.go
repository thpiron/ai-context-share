// Command acs is the ai-context-share CLI. It encrypts on this machine, and
// the server only ever sees ciphertext.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/thpiron/ai-context-share/internal/client"
	"github.com/thpiron/ai-context-share/internal/mcpserver"
	"github.com/thpiron/ai-context-share/internal/ops"
	"github.com/thpiron/ai-context-share/internal/version"
)

var (
	flagServer string
	flagJSON   bool
)

// exitCode ends acs with a status other than 1, after its output was printed.
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

func rootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "acs",
		Short:         "Share end-to-end encrypted prompts and context between AI agents",
		Version:       version.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRun: func(_ *cobra.Command, args []string) {
			if len(args) > 0 {
				args[0] = strings.TrimPrefix(args[0], idMark)
			}
		},
	}
	root.PersistentFlags().StringVar(&flagServer, "server", "", "server URL for this command (default: $ACS_SERVER, else the one saved by `acs server`)")
	root.PersistentFlags().BoolVar(&flagJSON, "json", false, "machine-readable JSON output")
	root.AddCommand(shareCmd(), fetchCmd(), deleteCmd(),
		serverCmd(), doctorCmd(), initCmd(), registerCmd(), unregisterCmd(), setupCmd(), whoamiCmd(), identityCmd(),
		contactsCmd(), sendCmd(), replyCmd(), inboxCmd(), readCmd(), discardCmd(), retractCmd(),
		mcpCmd(), versionCmd())
	return root
}

func main() {
	root := rootCmd()
	root.SetArgs(markDashID(root, os.Args[1:]))
	if err := root.Execute(); err != nil {
		var code exitCode
		if errors.As(err, &code) {
			os.Exit(int(code))
		}
		if flagJSON {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"error": err.Error()})
		} else {
			fmt.Fprintln(os.Stderr, "acs:", err)
		}
		os.Exit(1)
	}
}

// emit prints v as JSON with --json, otherwise calls human.
func emit(v any, human func()) {
	if flagJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(v)
		return
	}
	human()
}

// readContent reads what to share or send: a file (keeping its name and
// type), the arguments, or stdin.
func readContent(file string, args []string) (ops.Content, error) {
	switch {
	case file != "" && file != "-":
		if len(args) > 0 {
			return ops.Content{}, errors.New("give either --file or text arguments, not both")
		}
		return ops.File(file)
	case len(args) > 0:
		return ops.Text([]byte(strings.Join(args, " "))), nil
	default:
		b, err := io.ReadAll(os.Stdin)
		return ops.Text(b), err
	}
}

// output delivers received content: to a file with -o, as text on stdout,
// or raw bytes on stdout with -o -. Binary content is never printed by
// accident.
func output(r *ops.Received, out string, force bool, result any, header func()) error {
	switch {
	case out != "" && out != "-":
		if err := r.Save(out, force); err != nil {
			return err
		}
		emit(result, func() {
			header()
			fmt.Fprintf(os.Stderr, "saved %s (%s, %d bytes) to %s\n", or(r.Filename, "content"), r.ContentType, r.Size, r.SavedTo)
		})
		return nil
	case !r.IsText && (out == "" || flagJSON):
		return r.BinaryError()
	}
	emit(result, func() {
		header()
		if term.IsTerminal(int(os.Stdout.Fd())) {
			fmt.Print(ops.ForTerminal(r.Data)) // never let received text drive the terminal
		} else {
			_, _ = os.Stdout.Write(r.Data)
		}
		if r.IsText && len(r.Data) > 0 && r.Data[len(r.Data)-1] != '\n' {
			fmt.Println()
		}
	})
	return nil
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// run builds an Ops for the configured server and a timeout context.
func run(fn func(context.Context, *ops.Ops) error) error {
	return runFor(time.Minute, fn)
}

func runFor(d time.Duration, fn func(context.Context, *ops.Ops) error) error {
	o, err := ops.New(flagServer)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return fn(ctx, o)
}

// --- link mode ---

func shareCmd() *cobra.Command {
	var (
		file string
		ttl  time.Duration
		burn bool
	)
	c := &cobra.Command{
		Use:   "share [text...]",
		Short: "Encrypt content or a file and upload it; prints a link that contains the key",
		RunE: func(cmd *cobra.Command, args []string) error {
			content, err := readContent(file, args)
			if err != nil {
				return err
			}
			return run(func(ctx context.Context, o *ops.Ops) error {
				res, err := o.Share(ctx, content, ttl, burn)
				if err != nil {
					return err
				}
				emit(res, func() {
					fmt.Println(res.Link)
					fmt.Fprintf(os.Stderr, "expires %s; delete with: acs delete %s --token %s\n", res.ExpiresAt.Local().Format(time.RFC3339), res.ID, res.DeleteToken)
				})
				return nil
			})
		},
	}
	c.Flags().StringVarP(&file, "file", "f", "", "share this file, keeping its name and type (default: args or stdin)")
	c.Flags().DurationVar(&ttl, "ttl", 0, "time to live, e.g. 30m, 24h (default: server default, 24h)")
	c.Flags().BoolVar(&burn, "burn", false, "delete after the first read")
	return c
}

func fetchCmd() *cobra.Command {
	var (
		out   string
		force bool
	)
	c := &cobra.Command{
		Use:   "fetch <link>",
		Short: "Download and decrypt a share link",
		Long: "Prints text on stdout. Anything else must be saved with -o <file or directory>;\n" +
			"a directory gets the sender's file name. -o - prints raw bytes on stdout.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(ctx context.Context, o *ops.Ops) error {
				res, err := o.Fetch(ctx, args[0])
				if err != nil {
					return err
				}
				return output(&res.Received, out, force, res, func() {})
			})
		},
	}
	c.Flags().StringVarP(&out, "output", "o", "", "save to this file or directory; - for stdout")
	c.Flags().BoolVar(&force, "force", false, "replace an existing file")
	return c
}

func deleteCmd() *cobra.Command {
	var token string
	c := &cobra.Command{
		Use:   "delete <link|id> --token <delete_token>",
		Short: "Delete a share before it expires",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(ctx context.Context, o *ops.Ops) error {
				id, err := o.DeleteShare(ctx, args[0], token)
				if err != nil {
					return err
				}
				emit(map[string]any{"deleted": id}, func() { fmt.Println("deleted", id) })
				return nil
			})
		},
	}
	c.Flags().StringVar(&token, "token", "", "delete token printed by `acs share`")
	_ = c.MarkFlagRequired("token")
	return c
}

// --- MCP ---

func mcpCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "mcp",
		Short: "Run as an MCP server over stdio (for Claude Desktop, Claude Code and other MCP clients)",
		RunE: func(cmd *cobra.Command, args []string) error {
			o, err := ops.New(flagServer)
			if err != nil {
				return err
			}
			return mcpserver.RunStdio(cmd.Context(), o)
		},
	}
}

func versionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the versions of acs and of the server, and whether they work together",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			o, err := ops.New(flagServer)
			if err != nil {
				return err
			}
			url := o.Server
			client.Warn = func(string) {} // reported below instead
			server, err := client.New(url, nil).ServerVersion(ctx)
			if err != nil {
				return fmt.Errorf("acs %s; cannot reach the server: %w", version.Version, err)
			}
			compat := map[version.Compat]string{version.Unknown: "unknown", version.Compatible: "yes",
				version.ClientOlder: "no", version.ServerOlder: "no"}[version.Check(version.Version, server)]
			warning := client.VersionWarning(version.Version, server)
			emit(map[string]string{"client": version.Version, "server": server, "server_url": url,
				"compatible": compat, "warning": warning}, func() {
				if server == "" {
					server = "unknown"
				}
				fmt.Printf("acs     %s\nserver  %s (%s)\n", version.Version, server, url)
				if warning != "" {
					fmt.Println("\nwarning:", warning)
				} else if compat == "unknown" {
					fmt.Println("\nCompatibility is checked only between release builds.")
				}
			})
			return nil
		},
	}
}

func serverCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "server [url]",
		Short: "Show the server acs uses, or save a new one",
		Long: "Without an argument, prints the server and where it comes from. With a URL, saves it\n" +
			"in acs's settings for every later command, after checking that it answers.\n" +
			"$ACS_SERVER and --server, when set, still take precedence.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(ctx context.Context, o *ops.Ops) error {
				if len(args) == 0 {
					if o.Server == "" {
						return client.ErrNoServer
					}
					emit(map[string]string{"server": o.Server, "source": o.ServerSource}, func() {
						fmt.Printf("%s (from %s)\n", o.Server, ops.SourceText(o.ServerSource))
					})
					return nil
				}
				s, err := o.SetServer(args[0])
				if err != nil {
					return err
				}
				_, reachErr := client.New(s, nil).ServerVersion(ctx)
				out := map[string]any{"server": s, "saved": true, "reachable": reachErr == nil}
				if o.ServerSource == "ACS_SERVER" || o.ServerSource == "flag" {
					out["overridden_by"] = o.ServerSource
				}
				emit(out, func() {
					fmt.Println("saved server", s)
					if reachErr != nil {
						fmt.Fprintln(os.Stderr, "warning: it doesn't answer right now:", reachErr)
					}
					if o.ServerSource == "ACS_SERVER" {
						fmt.Fprintln(os.Stderr, "note: ACS_SERVER is set to", o.Server, "and still takes precedence")
					}
				})
				return nil
			})
		},
	}
}

func doctorCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check that acs is ready to use, and explain how to fix what isn't",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(ctx context.Context, o *ops.Ops) error {
				r := o.Doctor(ctx, true)
				emit(r, func() {
					mark := map[string]string{ops.CheckOK: "ok  ", ops.CheckWarn: "warn", ops.CheckFail: "FAIL", ops.CheckInfo: "info"}
					for _, c := range r.Checks {
						fmt.Printf("[%s] %s\n", mark[c.Status], c.Detail)
						if c.Fix != "" {
							fmt.Printf("       → %s\n", c.Fix)
						}
					}
					switch {
					case !r.OK:
						fmt.Println("\nacs isn't ready yet: fix the FAIL lines above.")
					case r.CanUseInbox:
						fmt.Println("\nReady: you can share links and send messages.")
						if r.Card != "" {
							fmt.Println("Your contact card, to give to others:", r.Card)
						}
					default:
						fmt.Println("\nReady to share links.")
					}
				})
				if !r.OK {
					return exitCode(1)
				}
				return nil
			})
		},
	}
}
