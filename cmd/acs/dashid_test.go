package main

import (
	"slices"
	"testing"

	"github.com/spf13/cobra"
)

func TestDashIDs(t *testing.T) {
	const id, tok = "-bjGspKekzBTm52sdCA3fw", "-H7J_aPZmlRnvpVjkmutoA"
	for _, tc := range []struct {
		args, want []string
		flag, val  string
	}{
		{args: []string{"read", id}, want: []string{id}},
		{args: []string{"read", "--json", "--keep", id}, want: []string{id}, flag: "keep", val: "true"},
		{args: []string{"--server", "http://x", "read", id, "--keep"}, want: []string{id}, flag: "keep", val: "true"},
		{args: []string{"--server=http://x", "read", id}, want: []string{id}, flag: "server", val: "http://x"},
		{args: []string{"read", "-o", tok, id}, want: []string{id}, flag: "output", val: tok},
		{args: []string{"read", "--", id}, want: []string{id}},
		{args: []string{"read", "abc", "--keep"}, want: []string{"abc"}, flag: "keep", val: "true"},
		{args: []string{"discard", id}, want: []string{id}},
		{args: []string{"reply", id, "some", "text"}, want: []string{id, "some", "text"}},
		{args: []string{"delete", id, "--token", tok}, want: []string{id}, flag: "token", val: tok},
		{args: []string{"delete", "--token", tok, id}, want: []string{id}, flag: "token", val: tok},
		{args: []string{"retract", "--token=" + tok, id}, want: []string{id}, flag: "token", val: tok},
	} {
		root := rootCmd()
		var got []string
		var ran *cobra.Command
		for _, c := range root.Commands() {
			c.RunE = func(c *cobra.Command, args []string) error { ran, got = c, args; return nil }
		}
		root.SetArgs(markDashID(root, tc.args))
		if err := root.Execute(); err != nil {
			t.Errorf("%q: %v", tc.args, err)
			continue
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%q: arguments %q, want %q", tc.args, got, tc.want)
		}
		if tc.flag != "" {
			if v := ran.Flags().Lookup(tc.flag).Value.String(); v != tc.val {
				t.Errorf("%q: --%s is %q, want %q", tc.args, tc.flag, v, tc.val)
			}
		}
	}

	// Unknown flags are still errors.
	root := rootCmd()
	root.SetArgs(markDashID(root, []string{"read", "-bogus", "abc"}))
	if root.Execute() == nil {
		t.Error("unknown flag accepted")
	}
}
