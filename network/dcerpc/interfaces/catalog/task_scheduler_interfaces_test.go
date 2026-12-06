package catalog

import (
	"slices"
	"testing"
)

func TestTaskSchedulerFamilyInterfaces(t *testing.T) {
	tests := []struct {
		uuid, name, executable string
		major                  uint16
		pipes                  []string
	}{
		{"0a74ef1c-41a4-4e06-83ae-dc74fb1cdd53", "IdleTask", "schedsvc.dll", 1, []string{`\pipe\atsvc`}},
		{"3a9ef155-691d-4449-8d05-09ad57031823", "TaskSchedulerPrivate", "schedsvc.dll", 1, []string{`\pipe\atsvc`}},
		{"33d84484-3626-47ee-8c6f-e7e98b113be1", "WPTaskScheduler", "WPTaskScheduler.dll", 2, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id := mustGUID(tt.uuid)
			entry, ok := Lookup(id, tt.major, 0)
			if !ok {
				t.Fatalf("Lookup(%s v%d.0) did not find the interface", tt.uuid, tt.major)
			}
			if entry.Name != tt.name || entry.Title == "" || entry.Description == "" ||
				entry.Executable != tt.executable || entry.Service != "Schedule" ||
				entry.Protocol != "" || !slices.Equal(entry.Pipes, tt.pipes) {
				t.Fatalf("Lookup(%s v%d.0) returned incorrect metadata: %+v", tt.uuid, tt.major, entry)
			}
			if !slices.ContainsFunc(SearchByService("Schedule"), func(item Interface) bool {
				return item.UUID == id && item.Version == entry.Version
			}) {
				t.Error("interface is missing from the Schedule service index")
			}
		})
	}
}
