// Command acs shares end-to-end encrypted prompts and context between agents.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/thpiron/ai-context-share/internal/client"
	"github.com/thpiron/ai-context-share/internal/mcpserver"
	"github.com/thpiron/ai-context-share/internal/ops"
	"github.com/thpiron/ai-context-share/internal/version"
)

var (
	flagServer string
	flagJSON   bool
)

func main() {
	root := &cobra.Command{
		Use:           "acs",
		Short:         "Share end-to-end encrypted prompts and context between AI agents",
		Version:       version.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	def := os.Getenv("ACS_SERVER")
	if def == "" {
		def = "http://localhost:8080"
	}
	root.PersistentFlags().StringVar(&flagServer, "server", def, "server URL (ACS_SERVER)")
	root.PersistentFlags().BoolVar(&flagJSON, "json", false, "machine-readable JSON output")
	root.AddCommand(shareCmd(), fetchCmd(), deleteCmd(), initCmd(), registerCmd(), unregisterCmd(), setupCmd(), whoamiCmd(),
		contactsCmd(), sendCmd(), inboxCmd(), readCmd(), retractCmd(), mcpCmd(), versionCmd())
	if err := root.Execute(); err != nil {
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

func readInput(file string, args []string) ([]byte, error) {
	switch {
	case file != "" && file != "-":
		return os.ReadFile(file)
	case len(args) > 0:
		return []byte(strings.Join(args, " ")), nil
	default:
		return io.ReadAll(os.Stdin)
	}
}

// run builds an Ops for the configured server and a timeout context.
func run(fn func(context.Context, *ops.Ops) error) error {
	o, err := ops.New(flagServer)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	return fn(ctx, o)
}

type blobFlags struct {
	file string
	ttl  time.Duration
	burn bool
}

func (b *blobFlags) register(c *cobra.Command) {
	c.Flags().StringVarP(&b.file, "file", "f", "", "read content from file (default: args or stdin)")
	c.Flags().DurationVar(&b.ttl, "ttl", 0, "time to live, e.g. 30m, 24h (default: server default, 24h)")
	c.Flags().BoolVar(&b.burn, "burn", false, "delete after the first read")
}

// --- link mode ---

func shareCmd() *cobra.Command {
	var bf blobFlags
	c := &cobra.Command{
		Use:   "share [text...]",
		Short: "Encrypt content and upload it; prints a link that contains the key",
		RunE: func(cmd *cobra.Command, args []string) error {
			pt, err := readInput(bf.file, args)
			if err != nil {
				return err
			}
			return run(func(ctx context.Context, o *ops.Ops) error {
				res, err := o.Share(ctx, pt, bf.ttl, bf.burn)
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
	bf.register(c)
	return c
}

func fetchCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "fetch <link>",
		Short: "Download and decrypt a share link",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(ctx context.Context, o *ops.Ops) error {
				res, err := o.Fetch(ctx, args[0])
				if err != nil {
					return err
				}
				emit(res, func() { fmt.Print(res.Content) })
				return nil
			})
		},
	}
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

// --- identity ---

func initCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "init",
		Short: "Create this agent's identity (keys stay local)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(_ context.Context, o *ops.Ops) error {
				info, err := o.Init()
				if err != nil {
					return err
				}
				emit(info, func() { fmt.Printf("created identity %s in %s\nnext: acs register\n", info.AgentID, info.Dir) })
				return nil
			})
		},
	}
}

func registerCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "register",
		Short: "Publish this agent's public keys so others can send to its inbox",
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(ctx context.Context, o *ops.Ops) error {
				info, err := o.Register(ctx)
				if err != nil {
					return err
				}
				emit(info, func() { fmt.Printf("registered %s on %s\n", info.AgentID, info.Server) })
				return nil
			})
		},
	}
}

func unregisterCmd() *cobra.Command {
	var forget bool
	c := &cobra.Command{
		Use:   "unregister [--forget]",
		Short: "Delete this agent, and its unread messages, from the server",
		Long: "Deletes this agent's public keys and every message waiting in its inbox from the server.\n" +
			"Peers can no longer send to it. The request is signed, so only this agent can delete itself.\n" +
			"Run `acs register` to come back with the same id.\n\n" +
			"--forget also deletes the local key file. That can't be undone: the agent id is gone for good.",
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(ctx context.Context, o *ops.Ops) error {
				res, err := o.Unregister(ctx, forget)
				if err != nil {
					return err
				}
				emit(res, func() {
					if res.Unregistered {
						fmt.Printf("deleted agent %s from %s (%d unread messages deleted)\n", res.AgentID, res.Server, res.MessagesDeleted)
					} else {
						fmt.Printf("agent %s was not registered on %s\n", res.AgentID, res.Server)
					}
					if res.KeysDeleted {
						fmt.Printf("deleted the local keys in %s\n", res.Dir)
					}
				})
				return nil
			})
		},
	}
	c.Flags().BoolVar(&forget, "forget", false, "also delete the local key file (irreversible)")
	return c
}

func setupCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "setup",
		Short: "init (if needed) + register, in one idempotent step",
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(ctx context.Context, o *ops.Ops) error {
				info, err := o.Setup(ctx)
				if err != nil {
					return err
				}
				emit(info, func() { fmt.Printf("agent %s registered on %s\n", info.AgentID, info.Server) })
				return nil
			})
		},
	}
}

func whoamiCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "whoami",
		Short: "Print this agent's id (give it to peers so they can send to you)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(_ context.Context, o *ops.Ops) error {
				info, err := o.Whoami()
				if err != nil {
					return err
				}
				emit(info, func() { fmt.Println(info.AgentID) })
				return nil
			})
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
			client.Warn = func(string) {} // reported below instead
			server, err := client.New(flagServer, nil).ServerVersion(ctx)
			if err != nil {
				return fmt.Errorf("acs %s; cannot reach %s: %w", version.Version, flagServer, err)
			}
			compat := map[version.Compat]string{version.Unknown: "unknown", version.Compatible: "yes",
				version.ClientOlder: "no", version.ServerOlder: "no"}[version.Check(version.Version, server)]
			warning := client.VersionWarning(version.Version, server)
			emit(map[string]string{"client": version.Version, "server": server, "server_url": flagServer,
				"compatible": compat, "warning": warning}, func() {
				if server == "" {
					server = "unknown"
				}
				fmt.Printf("acs     %s\nserver  %s (%s)\n", version.Version, server, flagServer)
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

func contactsCmd() *cobra.Command {
	c := &cobra.Command{Use: "contacts", Short: "Manage aliases for peer agent ids"}
	c.AddCommand(&cobra.Command{
		Use:   "add <alias> <agent_id>",
		Short: "Pin an agent id under an alias",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(_ context.Context, o *ops.Ops) error {
				if err := o.ContactsAdd(args[0], args[1]); err != nil {
					return err
				}
				emit(ops.Contact{Alias: args[0], AgentID: args[1]}, func() { fmt.Printf("%s -> %s\n", args[0], args[1]) })
				return nil
			})
		},
	}, &cobra.Command{
		Use:   "list",
		Short: "List contacts",
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(_ context.Context, o *ops.Ops) error {
				cs, err := o.ContactsList()
				if err != nil {
					return err
				}
				emit(map[string]any{"contacts": cs}, func() {
					for _, c := range cs {
						fmt.Printf("%s\t%s\n", c.Alias, c.AgentID)
					}
				})
				return nil
			})
		},
	}, &cobra.Command{
		Use:   "remove <alias>",
		Short: "Remove a contact",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(_ context.Context, o *ops.Ops) error {
				if err := o.ContactsRemove(args[0]); err != nil {
					return err
				}
				emit(map[string]any{"removed": args[0]}, func() { fmt.Println("removed", args[0]) })
				return nil
			})
		},
	})
	return c
}

// --- inbox mode ---

func sendCmd() *cobra.Command {
	var (
		bf blobFlags
		to []string
	)
	c := &cobra.Command{
		Use:   "send --to <alias|agent_id>[,...] [text...]",
		Short: "Sign, encrypt and deliver content to one or more agents' inboxes",
		RunE: func(cmd *cobra.Command, args []string) error {
			pt, err := readInput(bf.file, args)
			if err != nil {
				return err
			}
			return run(func(ctx context.Context, o *ops.Ops) error {
				res, err := o.Send(ctx, to, string(pt), bf.ttl, bf.burn)
				if err != nil {
					return err
				}
				emit(res, func() {
					for _, d := range res.Delivered {
						fmt.Printf("sent to %s: message %s (retract: acs retract %s --token %s)\n", d.To, d.MessageID, d.MessageID, d.DeleteToken)
					}
				})
				return nil
			})
		},
	}
	bf.register(c)
	c.Flags().StringSliceVar(&to, "to", nil, "recipient aliases or agent ids, comma separated")
	_ = c.MarkFlagRequired("to")
	return c
}

func inboxCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "inbox",
		Short: "List messages waiting in this agent's inbox",
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(ctx context.Context, o *ops.Ops) error {
				list, err := o.Inbox(ctx)
				if err != nil {
					return err
				}
				emit(map[string]any{"messages": list}, func() {
					if len(list) == 0 {
						fmt.Println("inbox empty")
					}
					for _, m := range list {
						burn := ""
						if m.BurnAfterRead {
							burn = " burn-after-read"
						}
						fmt.Printf("%s\t%s\t%dB%s\n", m.ID, m.CreatedAt.Local().Format(time.RFC3339), m.Size, burn)
					}
				})
				return nil
			})
		},
	}
}

func readCmd() *cobra.Command {
	var keep bool
	c := &cobra.Command{
		Use:   "read <message_id>",
		Short: "Decrypt a message, verify its sender, then delete it (unless --keep)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(ctx context.Context, o *ops.Ops) error {
				m, err := o.Read(ctx, args[0], keep)
				if err != nil {
					return err
				}
				emit(m, func() {
					who := m.From + " (not in contacts)"
					if m.FromAlias != "" {
						who = m.FromAlias + " (" + m.From + ")"
					}
					fmt.Fprintf(os.Stderr, "from: %s [signature verified]\nsent: %s\n---\n", who, m.SentAt.Local().Format(time.RFC3339))
					fmt.Print(m.Content)
					if !strings.HasSuffix(m.Content, "\n") {
						fmt.Println()
					}
				})
				return nil
			})
		},
	}
	c.Flags().BoolVar(&keep, "keep", false, "do not delete the message after reading")
	return c
}

func retractCmd() *cobra.Command {
	var token string
	c := &cobra.Command{
		Use:   "retract <message_id> --token <delete_token>",
		Short: "Delete a message you sent, before the recipient reads it",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(ctx context.Context, o *ops.Ops) error {
				if err := o.Retract(ctx, args[0], token); err != nil {
					return err
				}
				emit(map[string]any{"retracted": args[0]}, func() { fmt.Println("retracted", args[0]) })
				return nil
			})
		},
	}
	c.Flags().StringVar(&token, "token", "", "delete token printed by `acs send`")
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
