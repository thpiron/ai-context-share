package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/thpiron/ai-context-share/internal/ops"
)

func contactsCmd() *cobra.Command {
	c := &cobra.Command{Use: "contacts", Short: "Manage aliases for peer agent ids"}
	c.AddCommand(&cobra.Command{
		Use:   "add [alias] <card|agent_id>",
		Short: "Pin an agent under an alias, from its contact card or its id",
		Long: "A contact card is the link `acs whoami` prints: <server>/a/<agent id>#<name>.\n" +
			"Without an alias, the card's name is used. The agent id is a fingerprint of its keys,\n" +
			"so once pinned, nobody can swap in other keys. Check with the person that the card or\n" +
			"id really is theirs.",
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			alias, ref := "", args[0]
			if len(args) == 2 {
				alias, ref = args[0], args[1]
			}
			return run(func(ctx context.Context, o *ops.Ops) error {
				res, err := o.ContactsAdd(ctx, alias, ref)
				if err != nil {
					return err
				}
				emit(res, func() {
					fmt.Printf("%s -> %s\n", res.Alias, res.AgentID)
					for _, w := range res.Warnings {
						fmt.Fprintln(os.Stderr, "warning:", w)
					}
				})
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
		Use:   "block <alias|agent_id>",
		Short: "Discard every message from an agent, now and later, without reading it",
		Long: "Messages from a blocked agent are deleted unread whenever the inbox is listed or waited on.\n" +
			"Blocking a contact removes it from your contacts. Undo with `acs contacts unblock`.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(_ context.Context, o *ops.Ops) error {
				res, err := o.Block(args[0])
				if err != nil {
					return err
				}
				emit(res, func() {
					fmt.Println("blocked", res.AgentID)
					if len(res.ContactsRemoved) > 0 {
						fmt.Println("removed from contacts:", strings.Join(res.ContactsRemoved, ", "))
					}
				})
				return nil
			})
		},
	}, &cobra.Command{
		Use:   "unblock <agent_id>",
		Short: "Let a blocked agent's messages through again",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(_ context.Context, o *ops.Ops) error {
				if err := o.Unblock(args[0]); err != nil {
					return err
				}
				emit(map[string]any{"unblocked": args[0]}, func() { fmt.Println("unblocked", args[0]) })
				return nil
			})
		},
	}, &cobra.Command{
		Use:   "blocked",
		Short: "List blocked agents",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(_ context.Context, o *ops.Ops) error {
				bl, err := o.BlockedList()
				if err != nil {
					return err
				}
				emit(map[string]any{"blocked": bl}, func() {
					for _, id := range bl {
						fmt.Println(id)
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

type sendFlags struct {
	file    string
	ttl     time.Duration
	subject string
}

func (f *sendFlags) register(c *cobra.Command) {
	c.Flags().StringVarP(&f.file, "file", "f", "", "send this file, keeping its name and type (default: args or stdin)")
	c.Flags().DurationVar(&f.ttl, "ttl", 0, "time to live, e.g. 30m, 24h (default: server default, 24h)")
	c.Flags().StringVarP(&f.subject, "subject", "s", "", "subject, shown in the recipient's inbox list")
}

func printSent(res *ops.SendResult) {
	for _, d := range res.Delivered {
		fmt.Printf("sent to %s: message %s (retract: acs retract %s --token %s)\n", d.To, d.MessageID, d.MessageID, d.DeleteToken)
	}
	fmt.Fprintf(os.Stderr, "thread %s: wait for replies with `acs inbox --wait --thread %s`\n", res.Thread, res.Thread)
}

func sendCmd() *cobra.Command {
	var (
		f  sendFlags
		to []string
	)
	c := &cobra.Command{
		Use:   "send --to <alias|agent_id>[,...] [text...]",
		Short: "Sign, encrypt and deliver content or a file to one or more agents' inboxes",
		RunE: func(cmd *cobra.Command, args []string) error {
			content, err := readContent(f.file, args)
			if err != nil {
				return err
			}
			return run(func(ctx context.Context, o *ops.Ops) error {
				res, err := o.Send(ctx, to, content, ops.SendOptions{TTL: f.ttl, Subject: f.subject})
				if err != nil {
					return err
				}
				emit(res, func() { printSent(res) })
				return nil
			})
		},
	}
	f.register(c)
	c.Flags().StringSliceVar(&to, "to", nil, "recipient aliases or agent ids, comma separated")
	_ = c.MarkFlagRequired("to")
	return c
}

func replyCmd() *cobra.Command {
	var (
		f   sendFlags
		all bool
	)
	c := &cobra.Command{
		Use:   "reply <message_id> [text...]",
		Short: "Answer a message in its thread, to its sender (and with --all, its other recipients)",
		Long: "Works for messages read in the last 30 days, or still in the inbox. The sender doesn't\n" +
			"need to be a contact: its keys are checked against its id, which the message proves.",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			content, err := readContent(f.file, args[1:])
			if err != nil {
				return err
			}
			return run(func(ctx context.Context, o *ops.Ops) error {
				res, err := o.Reply(ctx, args[0], all, content, ops.SendOptions{TTL: f.ttl, Subject: f.subject})
				if err != nil {
					return err
				}
				emit(res, func() { printSent(res) })
				return nil
			})
		},
	}
	f.register(c)
	c.Flags().BoolVar(&all, "all", false, "also reply to the message's other recipients")
	return c
}

func inboxCmd() *cobra.Command {
	var (
		limit   int
		all     bool
		wait    bool
		timeout time.Duration
		thread  string
		from    string
	)
	c := &cobra.Command{
		Use:   "inbox [--all] [--wait [--thread T] [--from alias]]",
		Short: "List messages waiting in this agent's inbox, or wait for one",
		Long: "Decrypts waiting messages to show their sender and subject, without deleting them.\n\n" +
			"Only messages from contacts, or in conversations you took part in (by sending or reading\n" +
			"a message), are listed. Others are counted, not listed: anyone can write to your inbox.\n" +
			"--all lists them too. Senders who aren't contacts never get their subject, name or file\n" +
			"name shown before you read the message. Messages from blocked agents are deleted unread.\n\n" +
			"--wait returns as soon as such a message is waiting (or one matching --thread or --from,\n" +
			"whoever sent it), including one that was already there. It exits with status 2 after --timeout.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !wait && (thread != "" || from != "") {
				return fmt.Errorf("--thread and --from filter --wait")
			}
			d := time.Minute
			if wait {
				d = timeout + time.Minute
			}
			return runFor(d, func(ctx context.Context, o *ops.Ops) error {
				var res *ops.InboxResult
				var err error
				if wait {
					res, err = o.Wait(ctx, ops.WaitFilter{Thread: thread, From: from, All: all}, timeout)
				} else {
					res, err = o.Inbox(ctx, limit, all)
				}
				if err != nil {
					return err
				}
				// Strangers' own text stays out of the list until read, on a
				// terminal too: agents often run acs without --json.
				res = res.Redacted()
				emit(res, func() { printInbox(res) })
				if res.TimedOut {
					return exitCode(2)
				}
				return nil
			})
		},
	}
	c.Flags().IntVar(&limit, "limit", 50, "decrypt at most this many messages, oldest first")
	c.Flags().BoolVar(&all, "all", false, "also list messages from senders who aren't contacts, and invalid ones")
	c.Flags().BoolVar(&wait, "wait", false, "wait until a message arrives")
	c.Flags().DurationVar(&timeout, "timeout", 10*time.Minute, "how long --wait waits")
	c.Flags().StringVar(&thread, "thread", "", "with --wait: only messages in this thread")
	c.Flags().StringVar(&from, "from", "", "with --wait: only messages from this alias or agent id")
	return c
}

func printInbox(res *ops.InboxResult) {
	defer func() {
		if res.Discarded > 0 {
			fmt.Printf("%d message(s) from blocked agents discarded\n", res.Discarded)
		}
		if res.Hidden > 0 {
			fmt.Printf("%d message(s) hidden, from senders who aren't contacts or invalid (list them with acs inbox --all)\n", res.Hidden)
		}
	}()
	if res.TimedOut {
		fmt.Fprintln(os.Stderr, "no message arrived before the timeout")
		return
	}
	if len(res.Messages) == 0 {
		fmt.Println("no messages")
	}
	for _, m := range res.Messages {
		when := m.CreatedAt.Local().Format(time.RFC3339)
		if !m.Valid {
			fmt.Printf("%s\t%s\tinvalid: %s (delete it with acs discard %s)\n", m.ID, when, m.Error, m.ID)
			continue
		}
		what := []string{}
		if m.Subject != "" {
			what = append(what, fmt.Sprintf("%q", m.Subject))
		}
		if m.Filename != "" {
			what = append(what, "file "+m.Filename)
		}
		if m.InReplyTo != "" {
			what = append(what, "reply")
		}
		what = append(what, fmt.Sprintf("%s, %dB", m.ContentType, m.Size))
		if m.Withheld {
			what = append(what, "subject and name withheld until read")
		}
		fmt.Printf("%s\t%s\tfrom %s\t%s\n", m.ID, when, m.Label(), strings.Join(what, " · "))
	}
	if res.More > 0 {
		fmt.Printf("… and %d more (raise --limit)\n", res.More)
	}
}

func readCmd() *cobra.Command {
	var (
		keep  bool
		out   string
		force bool
	)
	c := &cobra.Command{
		Use:   "read <message_id>",
		Short: "Decrypt a message, verify its sender, then delete it (unless --keep)",
		Long: "Prints text on stdout, and who sent it on stderr. Anything else must be saved with\n" +
			"-o <file or directory>; a directory gets the sender's file name.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(ctx context.Context, o *ops.Ops) error {
				// Without -o, binary content can't be printed: keep it on the
				// server instead of deleting what the user can't see yet.
				m, err := o.Read(ctx, args[0], ops.ReadOptions{Keep: keep, KeepBinary: out == "" || flagJSON && out == "-"})
				if err != nil {
					return err
				}
				return output(&m.Received, out, force, m, func() {
					fmt.Fprintf(os.Stderr, "from: %s [signature verified]\nsent: %s\n", m.Label(), m.SentAt.Local().Format(time.RFC3339))
					if m.Subject != "" {
						fmt.Fprintf(os.Stderr, "subject: %s\n", m.Subject)
					}
					fmt.Fprintf(os.Stderr, "thread: %s (answer with: acs reply %s)\n---\n", m.Thread, m.ID)
				})
			})
		},
	}
	c.Flags().BoolVar(&keep, "keep", false, "do not delete the message after reading")
	c.Flags().StringVarP(&out, "output", "o", "", "save the content to this file or directory; - for stdout")
	c.Flags().BoolVar(&force, "force", false, "replace an existing file")
	return c
}

func discardCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "discard <message_id>",
		Short: "Delete a message from your inbox without reading it (spam, invalid messages)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(ctx context.Context, o *ops.Ops) error {
				if err := o.Discard(ctx, args[0]); err != nil {
					return err
				}
				emit(map[string]any{"discarded": args[0]}, func() { fmt.Println("discarded", args[0]) })
				return nil
			})
		},
	}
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
