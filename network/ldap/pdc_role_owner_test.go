package ldap

import (
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	ber "github.com/go-asn1-ber/asn1-ber"
	goldap "github.com/go-ldap/ldap/v3"
)

func TestGetPrincipalDomainControllerUsesRoleOwner(t *testing.T) {
	const defaultDomain = "DC=example,DC=test"
	const namedDomain = "DC=child,DC=example,DC=test"
	const stagedDomain = "DC=staged,DC=example,DC=test"
	const configuration = "CN=Configuration," + defaultDomain
	const defaultServer = "CN=DefaultOwner,CN=Servers,CN=Site,CN=Sites," + configuration
	const namedServer = `CN=Role\, Owner,CN=Servers,CN=Site,CN=Sites,` + configuration
	const defaultOwner = "CN=NTDS Settings," + defaultServer
	const namedOwner = "CN=NTDS Settings," + namedServer

	for _, test := range []struct {
		name      string
		domain    string
		roleOwner string
		wantHost  string
		wantReads []string
		wantError string
	}{
		{
			name: "default domain with two writable controllers", roleOwner: defaultOwner,
			wantHost: "owner.example.test", wantReads: []string{"root", "default role", "default owner"},
		},
		{
			name: "qualified DNS domain", domain: "child.example.test.", roleOwner: namedOwner,
			wantHost: "owner.child.example.test", wantReads: []string{"root", "partitions", "named role", "named owner"},
		},
		{
			name: "NetBIOS domain", domain: "CHILDLAB", roleOwner: namedOwner,
			wantHost: "owner.child.example.test", wantReads: []string{"root", "partitions", "named role", "named owner"},
		},
		{
			name: "escaped name is treated literally", domain: "CHILD*LAB", roleOwner: namedOwner,
			wantReads: []string{"root", "partitions"},
		},
		{
			name: "ambiguous domain", domain: "AMBIGUOUS", roleOwner: namedOwner,
			wantReads: []string{"root", "partitions"}, wantError: "multiple directory domains",
		},
		{
			name: "pre-created cross-reference", domain: "pending.example.test",
			wantReads: []string{"root", "partitions"},
		},
		{
			name:      "no assigned role owner",
			wantReads: []string{"root", "default role"},
		},
		{
			name: "invalid owner DN", roleOwner: "CN=NTDS Settings",
			wantReads: []string{"root", "default role"}, wantError: "fSMORoleOwner",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var reads []string
			session := pdcTestSession(t, func(base string, scope int, filter string, attrs []string) []*goldap.Entry {
				switch {
				case base == "" && scope == ScopeBaseObject:
					reads = append(reads, "root")
					return []*goldap.Entry{goldap.NewEntry("", map[string][]string{
						"defaultNamingContext": {defaultDomain}, "configurationNamingContext": {configuration},
					})}
				case strings.EqualFold(base, "CN=Partitions,"+configuration) && scope == ScopeSingleLevel:
					reads = append(reads, "partitions")
					if test.domain == "pending.example.test" && !strings.Contains(filter, "(!(enabled=FALSE))") {
						return []*goldap.Entry{goldap.NewEntry("CN=STAGED,"+base, map[string][]string{"nCName": {stagedDomain}})}
					}
					wantName := test.domain
					if wantName == "child.example.test." {
						wantName = "child.example.test"
					}
					if wantName == "CHILD*LAB" {
						wantName = `CHILD\2aLAB`
					}
					wantFilter := "(&(objectClass=crossRef)(systemFlags:1.2.840.113556.1.4.803:=2)(!(enabled=FALSE))(|(dnsRoot=" + wantName + ")(nETBIOSName=" + wantName + ")))"
					if filter != wantFilter || !reflect.DeepEqual(attrs, []string{"nCName"}) {
						t.Errorf("partitions search filter/attributes = %q/%v, want %q/[nCName]", filter, attrs, wantFilter)
					}
					if test.domain == "CHILD*LAB" || test.domain == "pending.example.test" {
						return nil
					}
					refs := []*goldap.Entry{goldap.NewEntry("CN=CHILDLAB,"+base, map[string][]string{"NCNAME": {namedDomain}})}
					if test.domain == "AMBIGUOUS" {
						refs = append(refs, goldap.NewEntry("CN=OTHER,"+base, map[string][]string{"nCName": {defaultDomain}}))
					}
					return refs
				case scope == ScopeBaseObject && (strings.EqualFold(base, defaultDomain) || strings.EqualFold(base, namedDomain)):
					kind := "default role"
					if strings.EqualFold(base, namedDomain) {
						kind = "named role"
					}
					reads = append(reads, kind)
					if filter != "(objectClass=domainDNS)" || !reflect.DeepEqual(attrs, []string{"fSMORoleOwner"}) {
						t.Errorf("role search filter/attributes = %q/%v, want (objectClass=domainDNS)/[fSMORoleOwner]", filter, attrs)
					}
					return []*goldap.Entry{goldap.NewEntry(base, map[string][]string{"fsmoroleowner": {test.roleOwner}})}
				case scope == ScopeBaseObject && strings.EqualFold(base, stagedDomain):
					reads = append(reads, "staged domain")
					return nil
				case scope == ScopeBaseObject && (strings.EqualFold(base, defaultServer) || strings.EqualFold(base, namedServer)):
					if filter != "(objectClass=server)" || !reflect.DeepEqual(attrs, []string{"dnsHostName"}) {
						t.Errorf("server search filter/attributes = %q/%v, want (objectClass=server)/[dnsHostName]", filter, attrs)
					}
					host := "owner.example.test"
					kind := "default owner"
					if strings.EqualFold(base, namedServer) {
						host = "owner.child.example.test"
						kind = "named owner"
					}
					reads = append(reads, kind)
					return pdcTestHostEntry(base, host)
				case base == defaultDomain && scope == ScopeWholeSubtree:
					reads = append(reads, "writable controller enumeration")
					if test.domain != "" {
						return nil
					}
					return []*goldap.Entry{
						goldap.NewEntry("CN=First,"+base, map[string][]string{"dnsHostName": {"first.example.test"}}),
						goldap.NewEntry("CN=Owner,"+base, map[string][]string{"dnsHostName": {"owner.example.test"}}),
					}
				default:
					t.Errorf("unexpected LDAP search base=%q scope=%d filter=%q", base, scope, filter)
					return nil
				}
			})
			host, err := session.GetPrincipalDomainController(test.domain)
			session.Close()
			if test.wantError == "" && err != nil {
				t.Errorf("GetPrincipalDomainController(%q): %v", test.domain, err)
			}
			if test.wantError != "" && (err == nil || !strings.Contains(err.Error(), test.wantError)) {
				t.Errorf("GetPrincipalDomainController(%q) error = %v, want %s", test.domain, err, test.wantError)
			}
			if host != test.wantHost {
				t.Errorf("PDC hostname = %q, want %q", host, test.wantHost)
			}
			if !reflect.DeepEqual(reads, test.wantReads) {
				t.Errorf("LDAP reads = %v, want %v", reads, test.wantReads)
			}
		})
	}
}

func pdcTestHostEntry(dn, host string) []*goldap.Entry {
	return []*goldap.Entry{goldap.NewEntry(dn, map[string][]string{"DNSHOSTNAME": {host}})}
}

func pdcTestSession(t *testing.T, search func(base string, scope int, filter string, attrs []string) []*goldap.Entry) *Session {
	t.Helper()
	local, peer := net.Pipe()
	if err := peer.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	connection := goldap.NewConn(local, false)
	connection.Start()
	connection.SetTimeout(4 * time.Second)

	done := make(chan struct{})
	go func() {
		defer close(done)
		defer peer.Close()
		for {
			packet, err := ber.ReadPacket(peer)
			if err != nil {
				return
			}
			messageID := packet.Children[0].Value.(int64)
			request := packet.Children[1]
			if request.Tag == goldap.ApplicationUnbindRequest {
				return
			}
			if request.Tag != goldap.ApplicationSearchRequest {
				t.Errorf("unexpected LDAP operation %d", request.Tag)
				return
			}
			filter, err := goldap.DecompileFilter(request.Children[6])
			if err != nil {
				t.Error(err)
				return
			}
			var attrs []string
			for _, attr := range request.Children[7].Children {
				attrs = append(attrs, attr.Data.String())
			}
			base := request.Children[0].Data.String()
			scope := int(request.Children[1].Value.(int64))
			for _, entry := range search(base, scope, filter, attrs) {
				if _, err := peer.Write(pdcTestEntryPacket(messageID, entry)); err != nil {
					t.Errorf("write LDAP entry: %v", err)
					return
				}
			}
			if _, err := peer.Write(ldapResultDone(messageID, goldap.ApplicationSearchResultDone)); err != nil {
				t.Errorf("write LDAP search result: %v", err)
				return
			}
		}
	}()
	t.Cleanup(func() {
		connection.Close()
		<-done
	})
	return &Session{connection: connection}
}

func pdcTestEntryPacket(messageID int64, entry *goldap.Entry) []byte {
	const universal = ber.ClassUniversal
	packet := ber.Encode(universal, ber.TypeConstructed, ber.TagSequence, nil, "")
	packet.AppendChild(ber.NewInteger(universal, ber.TypePrimitive, ber.TagInteger, messageID, ""))
	result := ber.Encode(ber.ClassApplication, ber.TypeConstructed, goldap.ApplicationSearchResultEntry, nil, "")
	result.AppendChild(ber.NewString(universal, ber.TypePrimitive, ber.TagOctetString, entry.DN, ""))
	attributes := ber.Encode(universal, ber.TypeConstructed, ber.TagSequence, nil, "")
	for _, attribute := range entry.Attributes {
		field := ber.Encode(universal, ber.TypeConstructed, ber.TagSequence, nil, "")
		field.AppendChild(ber.NewString(universal, ber.TypePrimitive, ber.TagOctetString, attribute.Name, ""))
		values := ber.Encode(universal, ber.TypeConstructed, ber.TagSet, nil, "")
		for _, value := range attribute.Values {
			values.AppendChild(ber.NewString(universal, ber.TypePrimitive, ber.TagOctetString, value, ""))
		}
		field.AppendChild(values)
		attributes.AppendChild(field)
	}
	result.AppendChild(attributes)
	packet.AppendChild(result)
	return packet.Bytes()
}
