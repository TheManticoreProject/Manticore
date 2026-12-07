package catalog

import (
	"fmt"
	"slices"
	"testing"
)

func TestCorroboratedHostServiceInterfaces(t *testing.T) {
	tests := []struct {
		uuid, name, executable, service string
		major                           uint16
	}{
		{"0d3e2735-cea0-4ecc-a9e2-41a2d81aed4e", "BackgroundWorkItemActivation", "bisrv.dll", "", 1},
		{"1b37ca91-76b1-4f5e-a3c7-2abfc61f2bb0", "BackgroundWorkItemRuntime", "bisrv.dll", "", 1},
		{"2d98a740-581d-41b9-aa0d-a88b9d5ce938", "BackgroundWorkItems", "bisrv.dll", "", 1},
		{"8bfc3be1-6def-4e2d-af74-7c47cd0ade4a", "BackgroundWorkItemsForUser", "bisrv.dll", "", 1},
		{"c605f9fb-f0a3-4e2a-a073-73560f8d9e3e", "BackgroundWorkItemSignal", "bisrv.dll", "", 1},
		{"2513bcbe-6cd4-4348-855e-7efb3c336dd3", "BackgroundTaskSessions", "bisrv.dll", "", 1},
		{"2513bcbe-6cd4-4348-855e-7efb3c336dd3", "BackgroundTaskSessions", "bisrv.dll", "", 2},
		{"20c40295-8dba-48e6-aebf-3e78ef3bb144", "BackgroundTaskSessionActivation", "bisrv.dll", "", 1},
		{"20c40295-8dba-48e6-aebf-3e78ef3bb144", "BackgroundTaskSessionActivation", "bisrv.dll", "", 2},
		{"857fb1be-084f-4fb5-b59c-4b2c4be5f0cf", "BackgroundTaskLaunchInfo", "bisrv.dll", "", 1},
		{"b8cadbaf-e84b-46b9-84f2-6f71c03f9e55", "BackgroundTaskLegacyExitCode", "bisrv.dll", "", 1},
		{"0fc77b1a-95d8-4a2e-a0c0-cff54237462b", "ForegroundActivationNotifications", "modernexecserver.dll", "", 0},
		{"8ec21e98-b5ce-4916-a3d6-449fa428a007", "ModernExecutionActivation", "modernexecserver.dll", "", 0},
		{"b1ef227e-dfa5-421e-82bb-67a6a129c496", "ModernExecutionState", "modernexecserver.dll", "", 0},
		{"1832bcf6-cab8-41d4-85d2-c9410764f75a", "ResourceManagerCore", "psmserviceexthost.dll", "", 1},
		{"2c7fd9ce-e706-4b40-b412-953107ef9bb0", "ProcessResourceManager", "psmserviceexthost.dll", "", 0},
		{"c521facf-09a9-42c5-b155-72388595cbf0", "ResourceManagerTransport", "psmserviceexthost.dll", "", 0},
		{"4dace966-a243-4450-ae3f-9b7bcb5315b8", "GameModeResourceManager", "psmserviceexthost.dll", "", 1},
		{"4dace966-a243-4450-ae3f-9b7bcb5315b8", "GameModeResourceManager", "psmserviceexthost.dll", "", 2},
		{"55e6b932-1979-45d6-90c5-7f6270724112", "ResourcePolicy", "resourcepolicyserver.dll", "", 1},
		{"76c217bc-c8b4-4201-a745-373ad9032b1a", "ApplicationEnergyUsage", "resourcepolicyserver.dll", "", 1},
		{"88abcbc3-34ea-76ae-8215-767520655a23", "GameConfiguration", "resourcepolicyserver.dll", "", 0},
		{"697dcda9-3ba9-4eb2-9247-e11f1901b0d2", "SystemEventsBrokerEvents", "systemeventsbrokerserver.dll", "SystemEventsBroker", 1},
		{"9b008953-f195-4bf9-bde0-4471971e58ed", "SystemEventsBrokerQuery", "systemeventsbrokerserver.dll", "SystemEventsBroker", 1},
		{"a500d4c6-0dd1-4543-bc0c-d5f93486eaf8", "TimeBrokerEvents", "timebrokerserver.dll", "TimeBrokerSvc", 1},
		{"d09bdeb5-6171-4a34-bfe2-06fa82652568", "BrokerEventManagement", "BrokerLib.dll", "", 1},
		{"fc48cd89-98d6-4628-9839-86f7a3e4161a", "VoIPBackgroundActivity", "ACPBackgroundManagerPolicy.dll", "", 1},
		{"7aeb6705-3ae6-471a-882d-f39c109edc12", "OperatorDataPlan", "wcmsvc.dll", "Wcmsvc", 1},
		{"abfb6ca3-0c5e-4734-9285-0aee72fe8d1c", "WindowsConnectionManager", "wcmsvc.dll", "Wcmsvc", 1},
		{"b37f900a-eae4-4304-a2ab-12bb668c0188", "ConnectionManagerNotifications", "wcmsvc.dll", "Wcmsvc", 1},
		{"e7f76134-9ef5-4949-a2d6-3368cc0988f3", "ConnectionManagerStandby", "wcmsvc.dll", "Wcmsvc", 1},
		{"4c9dbf19-d39e-4bb9-90ee-8f7179b20283", "TelemetryScenarios", "diagtrack.dll", "DiagTrack", 1},
		{"e38f5360-8572-473e-b696-1b46873beeab", "TelemetryTenants", "diagtrack.dll", "DiagTrack", 1},
		{"4a452661-8290-4b36-8fbe-7f4093a94978", "IRPCAsyncNotifyChannel", "spoolsv.exe", "Spooler", 1},
		{"76f226c3-ec14-4325-8a99-6a46348418af", "WMsg", "", "", 1},
		{"c9ac6db5-82b7-4e55-ae8a-e464ed7b4277", "SystemSessionNotifications", "SYSNTFY.dll", "", 1},
		{"f3f09ffd-fbcf-4291-944d-70ad6e0e73bb", "LogonController", "logoncontroller.dll", "", 1},
		{"3ca78105-a3a3-4a68-b458-1a606bab8fd6", "MultipleProviderNotification", "mpnotify.exe", "", 1},
	}
	recordedPipes := map[string][]string{
		"WMsg":                       {`\pipe\InitShutdown`},
		"SystemSessionNotifications": {`\pipe\lsass`},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s/v%d.0", tt.name, tt.major), func(t *testing.T) {
			entry, ok := Lookup(mustGUID(tt.uuid), tt.major, 0)
			if !ok {
				t.Fatalf("Lookup(%s v%d.0) did not find the interface", tt.uuid, tt.major)
			}
			if entry.Name != tt.name || entry.Title == "" || entry.Description == "" ||
				entry.Executable != tt.executable || entry.Service != tt.service ||
				entry.Protocol != "" || !slices.Equal(entry.Pipes, recordedPipes[tt.name]) {
				t.Errorf("Lookup(%s v%d.0) returned wrong metadata: %+v", tt.uuid, tt.major, entry)
			}
		})
	}
}
