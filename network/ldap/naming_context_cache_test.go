package ldap

import (
	"slices"
	"strings"
	"sync"
	"testing"

	goldap "github.com/go-ldap/ldap/v3"
)

func TestNamingContextAliasesReuseOneRootDSEReadPerConnection(t *testing.T) {
	const domain = "DC=first,DC=example"
	const config = "CN=Configuration," + domain
	const schema = "CN=Reported Schema," + config
	var reads []struct {
		base  string
		attrs []string
	}
	s := pdcTestSession(t, func(base string, _ int, _ string, attrs []string) []*goldap.Entry {
		reads = append(reads, struct {
			base  string
			attrs []string
		}{base, attrs})
		if base == "" {
			return []*goldap.Entry{goldap.NewEntry("", map[string][]string{
				"DEFAULTNAMINGCONTEXT":       {domain},
				"configurationNamingContext": {config},
				"schemaNamingContext":        {schema},
			})}
		}
		return nil
	})

	const concrete = "CN=Known," + domain
	for _, base := range []string{concrete, "", "configurationNamingContext", "SCHEMANAMINGCONTEXT", "defaultNamingContext"} {
		if _, err := s.Query(base, "(objectClass=*)", []string{"objectClass"}, ScopeBaseObject); err != nil {
			t.Fatalf("Query(%q): %v", base, err)
		}
	}
	if _, err := s.GetRootDSE(); err != nil {
		t.Fatal(err)
	}
	var bases []string
	for _, read := range reads {
		bases = append(bases, read.base)
	}
	wantBases := []string{concrete, "", domain, config, schema, domain, ""}
	if !slices.Equal(bases, wantBases) {
		t.Errorf("query bases = %v, want %v", bases, wantBases)
	}
	wantAttrs := []string{"defaultNamingContext", "configurationNamingContext", "schemaNamingContext"}
	if !slices.Equal(reads[1].attrs, wantAttrs) {
		t.Errorf("alias RootDSE attributes = %v, want %v", reads[1].attrs, wantAttrs)
	}
	if attrs := reads[len(reads)-1].attrs; !slices.Equal(attrs, []string{"*"}) {
		t.Errorf("explicit GetRootDSE attributes = %v, want [*]", attrs)
	}

	const replacement = "DC=second,DC=example"
	var otherBases []string
	other := pdcTestSession(t, func(base string, _ int, _ string, _ []string) []*goldap.Entry {
		otherBases = append(otherBases, base)
		if base == "" {
			return []*goldap.Entry{goldap.NewEntry("", map[string][]string{"defaultNamingContext": {replacement}})}
		}
		return nil
	})
	s.Close()
	s.connection = other.connection
	for i := 0; i < 2; i++ {
		if _, err := s.Query("", "(objectClass=*)", nil, ScopeBaseObject); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"", replacement, replacement}; !slices.Equal(otherBases, want) {
		t.Errorf("replacement connection query bases = %v, want %v", otherBases, want)
	}
}

func TestNamingContextAliasesRetryAnEmptyRootDSEResult(t *testing.T) {
	const domain = "DC=example,DC=com"
	const config = "CN=Configuration," + domain
	rootReads := 0
	var searches []string
	s := pdcTestSession(t, func(base string, _ int, _ string, _ []string) []*goldap.Entry {
		if base != "" {
			searches = append(searches, base)
			return nil
		}
		rootReads++
		if rootReads == 1 {
			return nil
		}
		return []*goldap.Entry{goldap.NewEntry("", map[string][]string{"configurationNamingContext": {config}})}
	})
	if _, err := s.Query("schemaNamingContext", "(objectClass=*)", nil, ScopeBaseObject); err == nil || !strings.Contains(err.Error(), "RootDSE") {
		t.Fatalf("first alias lookup = %v, want RootDSE error", err)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.Query("schemaNamingContext", "(objectClass=*)", nil, ScopeBaseObject); err != nil {
			t.Fatal(err)
		}
	}
	// Older peers that omit schemaNamingContext still use the configuration base.
	if want := []string{"CN=Schema," + config, "CN=Schema," + config}; !slices.Equal(searches, want) || rootReads != 2 {
		t.Errorf("got %d RootDSE reads and searches %v, want two RootDSE reads and %v", rootReads, searches, want)
	}
}

func TestConcurrentNamingContextAliasesShareOneRootDSERead(t *testing.T) {
	const domain = "DC=example,DC=com"
	rootReads := 0
	s := pdcTestSession(t, func(base string, _ int, _ string, _ []string) []*goldap.Entry {
		if base != "" {
			return nil
		}
		rootReads++
		return []*goldap.Entry{goldap.NewEntry("", map[string][]string{"defaultNamingContext": {domain}})}
	})
	var queries sync.WaitGroup
	for i := 0; i < 6; i++ {
		queries.Go(func() {
			if _, err := s.Query("", "(objectClass=*)", nil, ScopeBaseObject); err != nil {
				t.Error(err)
			}
		})
	}
	queries.Wait()
	if rootReads != 1 {
		t.Errorf("concurrent searches issued %d RootDSE reads, want 1", rootReads)
	}
}

func TestNamingContextAliasesRetryAnAttributeMissingFromTheCache(t *testing.T) {
	const domain = "DC=example,DC=com"
	const config = "CN=Configuration," + domain
	rootReads := 0
	var searched []string
	s := pdcTestSession(t, func(base string, _ int, _ string, attrs []string) []*goldap.Entry {
		if !slices.Equal(attrs, []string{"objectClass"}) {
			rootReads++
			names := map[string][]string{"configurationNamingContext": {config}}
			if rootReads > 1 {
				names = map[string][]string{"defaultNamingContext": {domain}}
			}
			return []*goldap.Entry{goldap.NewEntry("", names)}
		}
		searched = append(searched, base)
		return nil
	})
	if _, err := s.Query("", "(objectClass=*)", []string{"objectClass"}, ScopeBaseObject); err == nil {
		t.Error("default alias succeeded before defaultNamingContext was reported")
	}
	for _, alias := range []string{"configurationNamingContext", "", "configurationNamingContext"} {
		if _, err := s.Query(alias, "(objectClass=*)", []string{"objectClass"}, ScopeBaseObject); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{config, domain, config}; !slices.Equal(searched, want) || rootReads != 2 {
		t.Errorf("queried %v with %d RootDSE reads, want %v with two", searched, rootReads, want)
	}
}

func TestNamingContextAliasesDoNotSearchWhenTheDNIsUnreported(t *testing.T) {
	searches := 0
	s := pdcTestSession(t, func(_ string, _ int, _ string, attrs []string) []*goldap.Entry {
		if slices.Equal(attrs, []string{"objectClass"}) {
			searches++
			return nil
		}
		return []*goldap.Entry{goldap.NewEntry("", map[string][]string{"dnsHostName": {"server.example.com"}})}
	})
	for _, alias := range []string{"defaultNamingContext", "configurationNamingContext", "schemaNamingContext"} {
		if _, err := s.Query(alias, "(objectClass=*)", []string{"objectClass"}, ScopeBaseObject); err == nil {
			t.Errorf("Query(%q) succeeded without a reported naming context", alias)
		}
	}
	if searches != 0 {
		t.Errorf("unresolved aliases submitted %d searches, want zero", searches)
	}
}

func TestNamingContextAliasesUseLatestConfigurationDNForSchemaFallback(t *testing.T) {
	const domain = "DC=example,DC=com"
	const previous = "CN=Old," + domain
	const current = "CN=Current," + domain
	rootReads := 0
	var searched []string
	s := pdcTestSession(t, func(base string, _ int, _ string, _ []string) []*goldap.Entry {
		if base != "" {
			searched = append(searched, base)
			return nil
		}
		rootReads++
		names := map[string][]string{"configurationNamingContext": {previous}}
		if rootReads > 1 {
			names = map[string][]string{"configurationNamingContext": {current}, "defaultNamingContext": {domain}}
		}
		return []*goldap.Entry{goldap.NewEntry("", names)}
	})
	for _, alias := range []string{"schemaNamingContext", "", "schemaNamingContext", "configurationNamingContext"} {
		if _, err := s.Query(alias, "(objectClass=*)", nil, ScopeBaseObject); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"CN=Schema," + previous, domain, "CN=Schema," + current, current}; !slices.Equal(searched, want) || rootReads != 2 {
		t.Errorf("queried %v with %d RootDSE reads, want %v with two", searched, rootReads, want)
	}
}
