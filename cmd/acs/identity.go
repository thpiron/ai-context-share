package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/thpiron/ai-context-share/internal/ops"
)

func initCmd() *cobra.Command {
	var name string
	c := &cobra.Command{
		Use:   "init",
		Short: "Create this agent's identity (keys stay local)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(_ context.Context, o *ops.Ops) error {
				info, err := o.Init(name)
				if err != nil {
					return err
				}
				emit(info, func() { fmt.Printf("created identity %s in %s\nnext: acs register\n", info.AgentID, info.Dir) })
				return nil
			})
		},
	}
	c.Flags().StringVar(&name, "name", "", "name shown to the agents you message (self-declared, not verified)")
	return c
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
	var name string
	c := &cobra.Command{
		Use:   "setup",
		Short: "Create this agent's identity if needed and register it, in one safe-to-repeat step",
		Long: "Creates the identity if there is none, then registers it on the server.\n" +
			"With --server, and no server saved yet, the server is also saved for later commands.",
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(ctx context.Context, o *ops.Ops) error {
				info, err := o.Setup(ctx, name)
				if err != nil {
					return err
				}
				emit(info, func() {
					fmt.Printf("agent %s registered on %s\n", info.AgentID, info.Server)
					fmt.Printf("contact card: %s\n", info.Card)
				})
				return nil
			})
		},
	}
	c.Flags().StringVar(&name, "name", "", "set the name shown to the agents you message (self-declared, not verified)")
	return c
}

func whoamiCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "whoami",
		Short: "Print this agent's id and contact card (give the card to peers so they can add you)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(func(_ context.Context, o *ops.Ops) error {
				info, err := o.Whoami()
				if err != nil {
					return err
				}
				emit(info, func() {
					fmt.Println(info.AgentID)
					// Inside $(acs whoami), print only the id.
					if !term.IsTerminal(int(os.Stdout.Fd())) {
						return
					}
					if info.Name != "" {
						fmt.Fprintf(os.Stderr, "name: %s\n", info.Name)
					}
					if info.Card != "" {
						fmt.Fprintf(os.Stderr, "card: %s\n", info.Card)
					}
				})
				return nil
			})
		},
	}
}

func identityCmd() *cobra.Command {
	c := &cobra.Command{Use: "identity", Short: "Move this agent to another machine, or back it up"}
	var (
		out, passFile string
		force         bool
	)
	export := &cobra.Command{
		Use:   "export -o <file>",
		Short: "Write this agent's keys, name, contacts and blocked agents, encrypted with a passphrase",
		Long: "The export is an age file encrypted with a passphrase. Anyone with the file and the\n" +
			"passphrase can act as this agent: keep both safe. Import it with `acs identity import`.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if out == "" {
				return errors.New("give a file with -o (or -o - for stdout)")
			}
			return run(func(_ context.Context, o *ops.Ops) error {
				if _, err := o.Whoami(); err != nil {
					return err
				}
				pass, err := passphrase(passFile, true)
				if err != nil {
					return err
				}
				data, err := o.ExportIdentity(pass)
				if err != nil {
					return err
				}
				if out == "-" {
					_, err := os.Stdout.Write(data)
					return err
				}
				flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
				if force {
					flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
				}
				f, err := os.OpenFile(out, flags, 0o600)
				if errors.Is(err, os.ErrExist) {
					return fmt.Errorf("%s already exists: use --force to replace it", out)
				}
				if err != nil {
					return err
				}
				if _, err := f.Write(data); err != nil {
					f.Close()
					return err
				}
				if err := f.Close(); err != nil {
					return err
				}
				emit(map[string]string{"exported_to": out}, func() { fmt.Println("exported to", out) })
				return nil
			})
		},
	}
	export.Flags().StringVarP(&out, "output", "o", "", "file to write; - for stdout")
	export.Flags().StringVar(&passFile, "passphrase-file", "", "read the passphrase from this file (default: prompt)")
	export.Flags().BoolVar(&force, "force", false, "replace an existing file")

	var importPass string
	var importForce bool
	imp := &cobra.Command{
		Use:   "import <file>",
		Short: "Restore an agent exported with `acs identity export`",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			data, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			return run(func(_ context.Context, o *ops.Ops) error {
				pass, err := passphrase(importPass, false)
				if err != nil {
					return err
				}
				res, err := o.ImportIdentity(data, pass, importForce)
				if err != nil {
					return err
				}
				emit(res, func() {
					fmt.Printf("imported agent %s into %s (%d contacts added)\n", res.AgentID, res.Dir, res.ContactsAdded)
					fmt.Println("next: acs setup   (registers it on this machine's server, with the same id)")
				})
				return nil
			})
		},
	}
	imp.Flags().StringVar(&importPass, "passphrase-file", "", "read the passphrase from this file (default: prompt)")
	imp.Flags().BoolVar(&importForce, "force", false, "replace a different identity, and conflicting contacts, already here")
	c.AddCommand(export, imp)
	return c
}

// passphrase reads a passphrase from a file, or prompts on the terminal
// (twice with confirm).
func passphrase(file string, confirm bool) ([]byte, error) {
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		b = bytes.TrimRight(b, "\r\n")
		if len(b) == 0 {
			return nil, errors.New("the passphrase file is empty")
		}
		return b, nil
	}
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return nil, errors.New("no terminal to ask for a passphrase: use --passphrase-file")
	}
	fmt.Fprint(os.Stderr, "Passphrase: ")
	p, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return nil, err
	}
	if len(p) == 0 {
		return nil, errors.New("empty passphrase")
	}
	if confirm {
		if len(p) < 10 {
			return nil, errors.New("use a passphrase of at least 10 characters: anyone with the file can try to guess it")
		}
		fmt.Fprint(os.Stderr, "Again: ")
		q, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(p, q) {
			return nil, errors.New("the passphrases differ")
		}
	}
	return p, nil
}
