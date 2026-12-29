package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/mail"
)

// TestAMailDomainGoesWithItsDKIMRows: removing a mail domain removes its DKIM
// rows with it, in the one transaction, and leaves its neighbour's. The
// records it published stay named, each until it is withdrawn: Owners lists
// the removed domain while one is left.
func TestAMailDomainGoesWithItsDKIMRows(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx := context.Background()
			ms := s.Mail()
			if err := ms.Create(ctx, "mail.example.net", "example.net"); err != nil {
				t.Fatal(err)
			}
			if err := ms.AddDomain(ctx, "example.org"); err != nil {
				t.Fatal(err)
			}
			for _, d := range []string{"example.net", "example.org"} {
				for _, sel := range []string{"ap202612e", "ap202612r"} {
					if err := ms.PutDKIM(ctx, d, mail.DKIMRow{Selector: sel, Step: "signing", Since: 1}); err != nil {
						t.Fatal(err)
					}
				}
				if err := ms.PutOwned(ctx, d, mail.Owned{Record: mail.Record{Name: d, Type: "MX", Value: "10 mail.example.net"}, RemoteID: "id-" + d}); err != nil {
					t.Fatal(err)
				}
			}

			if err := ms.RemoveDomain(ctx, "example.org"); err != nil {
				t.Fatal(err)
			}
			if rows, err := ms.DKIM(ctx, "example.org"); err != nil || len(rows) != 0 {
				t.Fatalf("a removed domain's DKIM rows: %+v, %v", rows, err)
			}
			if rows, err := ms.DKIM(ctx, "example.net"); err != nil || len(rows) != 2 {
				t.Fatalf("the DKIM rows of the domain that stays: %+v, %v", rows, err)
			}
			if ds, err := ms.Domains(ctx); err != nil || !slices.Equal(ds, []string{"example.net"}) {
				t.Fatalf("the domains: %v, %v", ds, err)
			}
			if owners, err := ms.Owners(ctx); err != nil || !slices.Equal(owners, []string{"example.net", "example.org"}) {
				t.Fatalf("the owners while the removed domain's record is published: %v, %v", owners, err)
			}
			if err := ms.RemoveDomain(ctx, "example.org"); !errors.Is(err, mail.ErrNoDomain) {
				t.Fatalf("removing it again: %v", err)
			}

			if err := ms.DeleteOwned(ctx, "example.org", "example.org", "MX"); err != nil {
				t.Fatal(err)
			}
			if owners, err := ms.Owners(ctx); err != nil || !slices.Equal(owners, []string{"example.net"}) {
				t.Fatalf("the owners once it is withdrawn: %v, %v", owners, err)
			}
		})
	}
}
