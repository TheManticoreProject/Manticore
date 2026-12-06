package catalog

import (
	"slices"
	"testing"
)

func TestConnectionManagerPowerReferencesCatalogEntry(t *testing.T) {
	id := mustGUID("b3781086-6a54-489b-91c8-51d067172ab7")
	entry, ok := Lookup(id, 1, 0)
	if !ok {
		t.Fatal("Windows Connection Manager power reference interface v1.0 is absent")
	}
	if entry.Name != "ConnectionManagerPowerReferences" || entry.Executable != "wcmsvc.dll" ||
		entry.Service != "Wcmsvc" || entry.Title == "" || entry.Description == "" ||
		entry.Protocol != "" || len(entry.Pipes) != 0 {
		t.Fatalf("unexpected metadata: %+v", entry)
	}
	if !slices.ContainsFunc(SearchByService("Wcmsvc"), func(other Interface) bool {
		return other.UUID == id && other.Version == entry.Version
	}) {
		t.Error("power reference interface is absent from the Wcmsvc service index")
	}
}
