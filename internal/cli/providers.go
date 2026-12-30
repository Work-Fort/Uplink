// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
	"github.com/spf13/cobra"

	"github.com/Work-Fort/Uplink/internal/client"
)

func providers(c *connection) *cobra.Command {
	return group("providers", "Manage connections to mail providers", listProviders(c),
		asking(c, "get <provider-id>", "Show a provider", 1, func(cmd *cobra.Command, api *client.Client, args []string) (*uplinkv1.ProviderConnection, error) {
			return api.Provider(cmd.Context(), args[0])
		}, (*page).provider),
		providerQuota(c), createProvider(c), updateProvider(c),
		removing(c, "delete <provider-id>", "Delete a provider", "Deleted", func(ctx context.Context, api *client.Client, args []string) (int64, error) {
			now, err := api.Provider(ctx, args[0])
			return now.GetRevision(), err
		}, func(ctx context.Context, api *client.Client, args []string, revision int64) error {
			return api.DeleteProvider(ctx, args[0], revision)
		}))
}

func (p *page) provider(m *uplinkv1.ProviderConnection) {
	var can []string
	for _, k := range m.Capabilities {
		can = append(can, word(k))
	}
	p.facts("ID", m.Id, "Name", m.Name, "Kind", word(m.AdapterKind), "Secret reference", m.CredentialRef, "Capabilities", strings.Join(can, ", "), "Enabled", yes(m.GetEnabled()),
		"Daily limit", orNone(m.FortDailyRecipientCap), "Monthly limit", orNone(m.FortMonthlyRecipientCap),
		"Revision", fmt.Sprint(m.Revision), "Created", when(m.CreatedAt), "Updated", when(m.UpdatedAt))
}

func listProviders(c *connection) *cobra.Command {
	var p paging
	cmd := asking(c, "list", "List providers", 0, func(cmd *cobra.Command, api *client.Client, _ []string) (*uplinkv1.ListProviderConnectionsResponse, error) {
		return api.Providers(cmd.Context(), &uplinkv1.ListProviderConnectionsRequest{PageSize: p.size, PageToken: p.token})
	}, func(out *page, found *uplinkv1.ListProviderConnectionsResponse) {
		var rows [][]string
		for _, m := range found.Connections {
			rows = append(rows, []string{m.Id, m.Name, word(m.AdapterKind), m.CredentialRef, yes(m.GetEnabled())})
		}
		out.table("No providers.", []string{"ID", "NAME", "KIND", "SECRET REFERENCE", "ENABLED"}, rows)
		out.next("--page-token", found.NextPageToken)
	})
	p.addFlags(cmd)
	return cmd
}

func providerQuota(c *connection) *cobra.Command {
	return asking(c, "quota <provider-id>", "Show how much was sent over a provider, and its limits", 1, func(cmd *cobra.Command, api *client.Client, args []string) (*uplinkv1.ProviderQuotaStatus, error) {
		return api.ProviderQuota(cmd.Context(), args[0])
	}, func(p *page, q *uplinkv1.ProviderQuotaStatus) {
		p.facts("Provider", q.ConnectionId, "State", word(q.ThrottleState), "Used today", fmt.Sprint(q.GetFortDailyUsed()), "Daily limit", orNone(q.FortDailyCap),
			"Used this month", fmt.Sprint(q.GetFortMonthlyUsed()), "Monthly limit", orNone(q.FortMonthlyCap), "Try again", when(q.RetryAfter))
	})
}

// providerFlags are what can change of a provider.
type providerFlags struct {
	name, credential, daily, monthly string
	enabled                          bool
}

var providerChanges = []string{"name", "credential-ref", "enabled", "daily-cap", "monthly-cap"}

func (v *providerFlags) addFlags(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringVar(&v.name, "name", "", "name of the provider")
	f.StringVar(&v.credential, "credential-ref", "", "name of the secret that Uplink signs in with, never the secret itself")
	f.BoolVar(&v.enabled, "enabled", true, "use it, or not with --enabled=false")
	f.StringVar(&v.daily, "daily-cap", "", "most recipients of the Fort in a day: a number, or none")
	f.StringVar(&v.monthly, "monthly-cap", "", "most recipients of the Fort in a month: a number, or none")
}

func (v *providerFlags) caps() (daily, monthly *int64, err error) {
	return daily, monthly, errors.Join(limit("daily-cap", v.daily, 64, &daily), limit("monthly-cap", v.monthly, 64, &monthly))
}

func createProvider(c *connection) *cobra.Command {
	var v providerFlags
	var kind string
	cmd := asking(c, "create", "Add a provider", 0, func(cmd *cobra.Command, api *client.Client, _ []string) (*uplinkv1.ProviderConnection, error) {
		k, err := parse[uplinkv1.ProviderAdapterKind]("kind", kind)
		if err != nil {
			return nil, err
		}
		if k == nil {
			return nil, errors.New("--kind must be one of " + choices(uplinkv1.ProviderAdapterKind(0)))
		}
		in := &uplinkv1.CreateProviderConnectionRequest{Name: v.name, AdapterKind: *k, CredentialRef: v.credential, Enabled: v.enabled}
		daily, monthly, err := v.caps()
		if err != nil {
			return nil, err
		}
		in.FortDailyRecipientCap, in.FortMonthlyRecipientCap = daily, monthly
		return api.CreateProvider(cmd.Context(), in)
	}, (*page).provider)
	cmd.Long = `Adds a provider. Its servers, regions and keys are all in the secret that
--credential-ref names, which is set up where Uplink runs.`
	v.addFlags(cmd)
	cmd.Flags().StringVar(&kind, "kind", "", "what it is: "+choices(uplinkv1.ProviderAdapterKind(0)))
	require(cmd, "name", "kind", "credential-ref")
	return cmd
}

func updateProvider(c *connection) *cobra.Command {
	var v providerFlags
	var revision int64
	cmd := asking(c, "update <provider-id>", "Change a provider", 1, func(cmd *cobra.Command, api *client.Client, args []string) (*uplinkv1.ProviderConnection, error) {
		if !changed(cmd, providerChanges...) {
			return nil, errNothing
		}
		daily, monthly, err := v.caps()
		if err != nil {
			return nil, err
		}
		if err := expect(cmd, &revision, func() (int64, error) {
			now, err := api.Provider(cmd.Context(), args[0])
			return now.GetRevision(), err
		}); err != nil {
			return nil, err
		}
		in := &uplinkv1.UpdateProviderConnectionRequest{ExpectedRevision: revision, Name: given(cmd, "name", &v.name), CredentialRef: given(cmd, "credential-ref", &v.credential),
			Enabled: given(cmd, "enabled", &v.enabled)}
		if v.daily != "" {
			in.FortDailyRecipientCap = &uplinkv1.RecipientCapPatch{Recipients: daily}
		}
		if v.monthly != "" {
			in.FortMonthlyRecipientCap = &uplinkv1.RecipientCapPatch{Recipients: monthly}
		}
		return api.UpdateProvider(cmd.Context(), args[0], in)
	}, (*page).provider)
	cmd.Long = "Changes what has a flag, and leaves the rest as it is."
	v.addFlags(cmd)
	revisionFlag(cmd, &revision)
	return cmd
}

// given is the value of a flag that is there, or nil.
func given[T any](cmd *cobra.Command, flag string, value *T) *T {
	if cmd.Flags().Changed(flag) {
		return value
	}
	return nil
}
