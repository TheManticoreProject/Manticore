package catalog

// local holds well-known local/host RPC interfaces — the per-service NCALRPC
// and named-pipe interfaces a Windows host registers with the endpoint mapper
// (NGC/Windows Hello, the firewall, the biometric service, …). Most are not
// documented MS-* protocols, so the title is the friendly name the service
// itself reports to the endpoint mapper; the implementing image and hosting
// service are cross-checked against public Windows service references and are
// left empty where not well-established.
var local = []Interface{
	// Application Information / UAC elevation (appinfo.dll, Appinfo service).
	{UUID: mustGUID("201ef99a-7fa0-444c-9399-19ba84f12a1a"), Version: v(1, 0), Name: "AppInfo", Title: "Application Information (UAC)", Description: "Application Information service (UAC elevation).", Executable: "appinfo.dll", Service: "Appinfo"},
	{UUID: mustGUID("58e604e8-9adb-4d2e-a464-3b0683fb1480"), Version: v(1, 0), Name: "AppInfo", Title: "Application Information (UAC)", Description: "Application Information service (UAC elevation).", Executable: "appinfo.dll", Service: "Appinfo"},
	{UUID: mustGUID("5f54ce7d-5b79-4175-8584-cb65313a0e98"), Version: v(1, 0), Name: "AppInfo", Title: "Application Information (UAC)", Description: "Application Information service (UAC elevation).", Executable: "appinfo.dll", Service: "Appinfo"},
	{UUID: mustGUID("fb9a3757-cff0-4db0-b9fc-bd6c131612fd"), Version: v(1, 0), Name: "AppInfo", Title: "Application Information (UAC)", Description: "Application Information service (UAC elevation).", Executable: "appinfo.dll", Service: "Appinfo"},
	{UUID: mustGUID("fd7a0523-dc70-43dd-9b2e-9c5ed48225b1"), Version: v(1, 0), Name: "AppInfo", Title: "Application Information (UAC)", Description: "Application Information service (UAC elevation).", Executable: "appinfo.dll", Service: "Appinfo"},

	// Windows Defender Firewall: Base Filtering Engine + the firewall APIs.
	{UUID: mustGUID("dd490425-5325-4565-b774-7e27d6c09c24"), Version: v(1, 0), Name: "BFE", Title: "Base Firewall Engine API", Description: "Base Filtering Engine (Windows Filtering Platform).", Executable: "bfe.dll", Service: "BFE"},
	{UUID: mustGUID("2fb92682-6599-42dc-ae13-bd2ca89bd11c"), Version: v(1, 0), Name: "FwApis", Title: "Windows Firewall APIs", Description: "Windows Defender Firewall management.", Executable: "mpssvc.dll", Service: "MpsSvc"},
	{UUID: mustGUID("7f9d11bf-7fb9-436b-a812-b2d50c5d4c03"), Version: v(1, 0), Name: "FwApis", Title: "Windows Firewall APIs", Description: "Windows Defender Firewall management.", Executable: "mpssvc.dll", Service: "MpsSvc"},
	{UUID: mustGUID("f47433c3-3e9d-4157-aad4-83aa1f5c2d4c"), Version: v(1, 0), Name: "FwApis", Title: "Windows Firewall APIs", Description: "Windows Defender Firewall management.", Executable: "mpssvc.dll", Service: "MpsSvc"},

	// DHCP client.
	{UUID: mustGUID("3c4728c5-f0ab-448b-bda1-6ce01eb0a6d5"), Version: v(1, 0), Name: "DHCPClient", Title: "DHCP Client LRPC Endpoint", Description: "DHCP client service.", Executable: "dhcpcsvc.dll", Service: "Dhcp"},
	{UUID: mustGUID("3c4728c5-f0ab-448b-bda1-6ce01eb0a6d6"), Version: v(1, 0), Name: "DHCPv6Client", Title: "DHCPv6 Client LRPC Endpoint", Description: "DHCPv6 client service.", Executable: "dhcpcsvc6.dll", Service: "Dhcp"},

	// EFS and DFS-R.
	{UUID: mustGUID("04eeb297-cbf4-466b-8a2a-bfd6a2f10bba"), Version: v(1, 0), Name: "EfsK", Title: "EFSK RPC Interface", Description: "Encrypting File System key service interface.", Executable: "efssvc.dll"},
	{UUID: mustGUID("897e2e5f-93f3-4376-9c9c-fd2277495c27"), Version: v(1, 0), Name: "Frs2", Title: "DFS Replication (FRS2)", Description: "Distributed File System Replication.", Executable: "dfsrs.exe", Service: "DFSR", Protocol: "MS-FRS2"},

	// Group Policy client.
	{UUID: mustGUID("2eb08e3e-639f-4fba-97b1-14f878961076"), Version: v(1, 0), Name: "GroupPolicy", Title: "Group Policy RPC Interface", Description: "Group Policy client service.", Executable: "gpsvc.dll", Service: "gpsvc"},

	// CNG Key Isolation.
	{UUID: mustGUID("b25a52bf-e5dd-4f4a-aea6-8ca7272a0e86"), Version: v(2, 0), Name: "KeyIso", Title: "CNG Key Isolation", Description: "Isolates private keys in the LSA process.", Executable: "keyiso.dll", Service: "KeyIso"},

	// Microsoft Passport / Windows Hello (NGC), all hosted by ngcsvc.dll.
	{UUID: mustGUID("0e3ae095-8a23-48f4-9782-03c1594a890e"), Version: v(1, 0), Name: "NgcKsp", Title: "NGC Service KSP RPC Interface", Description: "Windows Hello (NGC) key storage provider.", Executable: "ngcsvc.dll", Service: "NgcSvc"},
	{UUID: mustGUID("9cbc9d3a-7586-4814-8d70-18737dcbe523"), Version: v(1, 0), Name: "NgcLocalAccountVault", Title: "NGC Service LocalAccount Vault Interface", Description: "Windows Hello (NGC) local account vault.", Executable: "ngcsvc.dll", Service: "NgcSvc"},
	{UUID: mustGUID("c225e799-29de-42af-bc05-1e2127cc056e"), Version: v(1, 0), Name: "NgcManagement", Title: "NGC Service Management RPC Interface", Description: "Windows Hello (NGC) management.", Executable: "ngcsvc.dll", Service: "NgcSvc"},
	{UUID: mustGUID("2c2fd034-05cb-4f44-a75d-2a5cf81499c1"), Version: v(1, 0), Name: "NgcRemotePairing", Title: "NGC Service Remote Pairing RPC Interface", Description: "Windows Hello (NGC) remote pairing.", Executable: "ngcsvc.dll", Service: "NgcSvc"},
	{UUID: mustGUID("2b70bed6-1757-4d22-9f39-448589fbebf5"), Version: v(1, 0), Name: "NgcTicket", Title: "NGC Service Ticket RPC Interface", Description: "Windows Hello (NGC) ticket service.", Executable: "ngcsvc.dll", Service: "NgcSvc"},
	{UUID: mustGUID("51a227ae-825b-41f2-b4a9-1ac9557a1018"), Version: v(1, 0), Name: "NgcPopKey", Title: "Ngc Pop Key Service", Description: "Windows Hello (NGC) proof-of-possession key.", Executable: "ngcsvc.dll", Service: "NgcSvc"},
	{UUID: mustGUID("8fb74744-b2ff-4c00-be0d-9ef9a191fe1b"), Version: v(1, 0), Name: "NgcPopKey", Title: "Ngc Pop Key Service", Description: "Windows Hello (NGC) proof-of-possession key.", Executable: "ngcsvc.dll", Service: "NgcSvc"},

	// NGC handler interfaces (LRPC), ngcsvc.dll.
	{UUID: mustGUID("e6f89680-fc98-11e3-80d4-10604b681cfa"), Version: v(1, 0), Name: "INgcGidsHandler", Title: "INgcGidsHandler", Description: "Windows Hello (NGC) GIDS smart-card handler.", Executable: "ngcsvc.dll", Service: "NgcSvc"},
	{UUID: mustGUID("2d24ff0b-1bab-404c-a0fd-42c85577bf68"), Version: v(1, 0), Name: "INgcHandler", Title: "INgcHandler", Description: "Windows Hello (NGC) handler.", Executable: "ngcsvc.dll", Service: "NgcSvc"},
	{UUID: mustGUID("30034843-029d-46ec-8fff-5d12987f85c4"), Version: v(1, 0), Name: "INgcProvisioningHandler", Title: "INgcProvisioningHandler", Description: "Windows Hello (NGC) provisioning handler.", Executable: "ngcsvc.dll", Service: "NgcSvc"},
	{UUID: mustGUID("8bef2320-f308-4720-b913-0129cecfa6b9"), Version: v(1, 0), Name: "IVscProvisioningHandler", Title: "IVscProvisioningHandler", Description: "Virtual smart card provisioning handler."},

	// Network services.
	{UUID: mustGUID("7ea70bcf-48af-4f6a-8968-6a440754d5fa"), Version: v(1, 0), Name: "NSI", Title: "Network Store Interface", Description: "Network Store Interface service.", Executable: "nsisvc.dll", Service: "nsi"},
	{UUID: mustGUID("552d076a-cb29-4e44-8b6a-d15e59e2c0af"), Version: v(1, 0), Name: "IPTransition", Title: "IP Transition Configuration endpoint", Description: "IP Helper IP transition configuration.", Executable: "iphlpsvc.dll", Service: "iphlpsvc"},
	{UUID: mustGUID("e40f7b57-7a25-4cd3-a135-7f7d3df9d16b"), Version: v(1, 0), Name: "NetworkConnectionBroker", Title: "Network Connection Broker server endpoint", Description: "Network Connection Broker.", Executable: "ncbservice.dll", Service: "NcbService"},
	{UUID: mustGUID("5222821f-d5e2-4885-84f1-5f6185a0ec41"), Version: v(1, 0), Name: "NetworkConnectionBroker", Title: "Network Connection Broker server endpoint (NCB Reset)", Description: "Network Connection Broker (NCB reset module).", Executable: "ncbservice.dll", Service: "NcbService"},
	{UUID: mustGUID("3473dd4d-2e88-4006-9cba-22570909dd10"), Version: v(5, 1), Name: "WinHttpAutoProxy", Title: "WinHTTP Web Proxy Auto-Discovery Service", Description: "WinHTTP WPAD proxy auto-discovery.", Executable: "winhttp.dll", Service: "WinHttpAutoProxySvc"},

	// Program Compatibility Assistant, biometrics, user manager, software protection.
	{UUID: mustGUID("0767a036-0d22-48aa-ba69-b619480f38cb"), Version: v(1, 0), Name: "PcaSvc", Title: "Program Compatibility Assistant", Description: "Program Compatibility Assistant service.", Executable: "pcasvc.dll", Service: "PcaSvc"},
	{UUID: mustGUID("4be96a0f-9f52-4729-a51d-c70610f118b0"), Version: v(1, 0), Name: "wbiosrvc", Title: "Windows Biometric Service", Description: "Windows Biometric Service.", Executable: "wbiosrvc.dll", Service: "WbioSrvc"},
	{UUID: mustGUID("c0e9671e-33c6-4438-9464-56b2e1b1c7b4"), Version: v(1, 0), Name: "wbiosrvc", Title: "Windows Biometric Service", Description: "Windows Biometric Service.", Executable: "wbiosrvc.dll", Service: "WbioSrvc"},
	{UUID: mustGUID("0d3c7f20-1c8d-4654-a1b3-51563b298bda"), Version: v(1, 0), Name: "UserMgrCli", Title: "User Manager", Description: "User Manager service client interface.", Executable: "usermgr.dll", Service: "UserManager"},
	{UUID: mustGUID("b18fbab6-56f8-4702-84e0-41053293a869"), Version: v(1, 0), Name: "UserMgrCli", Title: "User Manager", Description: "User Manager service client interface.", Executable: "usermgr.dll", Service: "UserManager"},
	{UUID: mustGUID("9435cc56-1d9c-4924-ac7d-b60a2c3520e1"), Version: v(1, 0), Name: "SPPSVC", Title: "Software Protection Platform", Description: "Software licensing / activation service.", Executable: "sppsvc.exe", Service: "sppsvc"},

	// Remote registry performance-counter interface and the legacy LanMan API.
	{UUID: mustGUID("da5a86c5-12c2-4943-ab30-7f74a813d853"), Version: v(1, 0), Name: "RemoteRegistryPerflib", Title: "RemoteRegistry Perflib Interface", Description: "Remote performance-counter (perflib) interface.", Executable: "regsvc.dll", Service: "RemoteRegistry"},
	{UUID: mustGUID("98716d03-89ac-44c7-bb8c-285824e51c4a"), Version: v(1, 0), Name: "XactSrv", Title: "XactSrv (LanMan API)", Description: "Legacy LanMan transaction (XactSrv) interface.", Executable: "srvsvc.dll", Service: "LanmanServer"},

	// Task Scheduler SASec (legacy 'at', documented as MS-TSCH alongside ATSvc).
	{UUID: mustGUID("378e52b0-c0a9-11cf-822d-00aa0051e40f"), Version: v(1, 0), Name: "SASec", Title: "Task Scheduler (SASec)", Description: "Task Scheduler SASec interface.", Executable: "schedsvc.dll", Service: "Schedule", Protocol: "MS-TSCH", Pipes: []string{`\pipe\atsvc`}},

	// Private interfaces in the Schedule service, identified by Windows symbol and endpoint inventories.
	{UUID: mustGUID("0a74ef1c-41a4-4e06-83ae-dc74fb1cdd53"), Version: v(1, 0), Name: "IdleTask", Title: "Task Scheduler Idle Tasks", Description: "Registers and manages tasks that run while the system is idle.", Executable: "schedsvc.dll", Service: "Schedule", Pipes: []string{`\pipe\atsvc`}},
	{UUID: mustGUID("3a9ef155-691d-4449-8d05-09ad57031823"), Version: v(1, 0), Name: "TaskSchedulerPrivate", Title: "Private Task Scheduler Interface", Description: "Manages tasks and background execution state through the private Scheduler interface.", Executable: "schedsvc.dll", Service: "Schedule", Pipes: []string{`\pipe\atsvc`}},
	{UUID: mustGUID("33d84484-3626-47ee-8c6f-e7e98b113be1"), Version: v(2, 0), Name: "WPTaskScheduler", Title: "WPTaskScheduler Interface", Description: "Manages schedules through the WPTaskScheduler component.", Executable: "WPTaskScheduler.dll", Service: "Schedule"},

	// Background infrastructure work items and execution sessions.
	{UUID: mustGUID("0d3e2735-cea0-4ecc-a9e2-41a2d81aed4e"), Version: v(1, 0), Name: "BackgroundWorkItemActivation", Title: "Background Work Item Activation", Description: "Activates and manages background work items.", Executable: "bisrv.dll"},
	{UUID: mustGUID("1b37ca91-76b1-4f5e-a3c7-2abfc61f2bb0"), Version: v(1, 0), Name: "BackgroundWorkItemRuntime", Title: "Background Work Item Runtime", Description: "Associates background work items with events and manages their runtime state.", Executable: "bisrv.dll"},
	{UUID: mustGUID("2d98a740-581d-41b9-aa0d-a88b9d5ce938"), Version: v(1, 0), Name: "BackgroundWorkItems", Title: "Background Work Items", Description: "Activates and manages background work items.", Executable: "bisrv.dll"},
	{UUID: mustGUID("8bfc3be1-6def-4e2d-af74-7c47cd0ade4a"), Version: v(1, 0), Name: "BackgroundWorkItemsForUser", Title: "Per-User Background Work Items", Description: "Activates work items and manages application state for a specified user.", Executable: "bisrv.dll"},
	{UUID: mustGUID("c605f9fb-f0a3-4e2a-a073-73560f8d9e3e"), Version: v(1, 0), Name: "BackgroundWorkItemSignal", Title: "Background Work Item Signal", Description: "Signals a background infrastructure event.", Executable: "bisrv.dll"},
	{UUID: mustGUID("2513bcbe-6cd4-4348-855e-7efb3c336dd3"), Version: v(1, 0), Name: "BackgroundTaskSessions", Title: "Background Task Sessions", Description: "Manages sessions and launches background tasks.", Executable: "bisrv.dll"},
	{UUID: mustGUID("2513bcbe-6cd4-4348-855e-7efb3c336dd3"), Version: v(2, 0), Name: "BackgroundTaskSessions", Title: "Background Task Sessions", Description: "Manages sessions and launches background tasks.", Executable: "bisrv.dll"},
	{UUID: mustGUID("20c40295-8dba-48e6-aebf-3e78ef3bb144"), Version: v(1, 0), Name: "BackgroundTaskSessionActivation", Title: "Background Task Session Activation", Description: "Manages sessions and launches background tasks.", Executable: "bisrv.dll"},
	{UUID: mustGUID("20c40295-8dba-48e6-aebf-3e78ef3bb144"), Version: v(2, 0), Name: "BackgroundTaskSessionActivation", Title: "Background Task Session Activation", Description: "Manages sessions and launches background tasks.", Executable: "bisrv.dll"},
	{UUID: mustGUID("857fb1be-084f-4fb5-b59c-4b2c4be5f0cf"), Version: v(1, 0), Name: "BackgroundTaskLaunchInfo", Title: "Background Task Launch Information", Description: "Queries background task launch information.", Executable: "bisrv.dll"},
	{UUID: mustGUID("b8cadbaf-e84b-46b9-84f2-6f71c03f9e55"), Version: v(1, 0), Name: "BackgroundTaskLegacyExitCode", Title: "Background Task Legacy Exit Code", Description: "Reports the exit code of a legacy background task.", Executable: "bisrv.dll"},

	// Modern execution and foreground activation.
	{UUID: mustGUID("0fc77b1a-95d8-4a2e-a0c0-cff54237462b"), Version: v(0, 0), Name: "ForegroundActivationNotifications", Title: "Foreground Activation Notifications", Description: "Registers CoreUI endpoints for notifications about foreground activation.", Executable: "modernexecserver.dll"},
	{UUID: mustGUID("8ec21e98-b5ce-4916-a3d6-449fa428a007"), Version: v(0, 0), Name: "ModernExecutionActivation", Title: "Modern Execution Activation", Description: "Registers CoreUI endpoints and launches tasks.", Executable: "modernexecserver.dll"},
	{UUID: mustGUID("b1ef227e-dfa5-421e-82bb-67a6a129c496"), Version: v(0, 0), Name: "ModernExecutionState", Title: "Modern Execution State", Description: "Queries foreground activation and debugging state.", Executable: "modernexecserver.dll"},

	// Process resource management and policy.
	{UUID: mustGUID("1832bcf6-cab8-41d4-85d2-c9410764f75a"), Version: v(1, 0), Name: "ResourceManagerCore", Title: "Resource Manager Core", Description: "Connects to the resource manager and registers activity host callbacks.", Executable: "psmserviceexthost.dll"},
	{UUID: mustGUID("2c7fd9ce-e706-4b40-b412-953107ef9bb0"), Version: v(0, 0), Name: "ProcessResourceManager", Title: "Process Resource Manager", Description: "Registers process resources and manages memory limits.", Executable: "psmserviceexthost.dll"},
	{UUID: mustGUID("c521facf-09a9-42c5-b155-72388595cbf0"), Version: v(0, 0), Name: "ResourceManagerTransport", Title: "Resource Manager Transport", Description: "Connects to the resource manager and acquires resource sets.", Executable: "psmserviceexthost.dll"},
	{UUID: mustGUID("4dace966-a243-4450-ae3f-9b7bcb5315b8"), Version: v(1, 0), Name: "GameModeResourceManager", Title: "Game Mode Resource Manager", Description: "Registers processes with the Game Mode resource manager.", Executable: "psmserviceexthost.dll"},
	{UUID: mustGUID("4dace966-a243-4450-ae3f-9b7bcb5315b8"), Version: v(2, 0), Name: "GameModeResourceManager", Title: "Game Mode Resource Manager", Description: "Registers processes with the Game Mode resource manager.", Executable: "psmserviceexthost.dll"},
	{UUID: mustGUID("55e6b932-1979-45d6-90c5-7f6270724112"), Version: v(1, 0), Name: "ResourcePolicy", Title: "Resource Policy", Description: "Queries and creates resource policies.", Executable: "resourcepolicyserver.dll"},
	{UUID: mustGUID("76c217bc-c8b4-4201-a745-373ad9032b1a"), Version: v(1, 0), Name: "ApplicationEnergyUsage", Title: "Application Energy Usage", Description: "Queries and resets application energy usage statistics.", Executable: "resourcepolicyserver.dll"},
	{UUID: mustGUID("88abcbc3-34ea-76ae-8215-767520655a23"), Version: v(0, 0), Name: "GameConfiguration", Title: "Game Configuration", Description: "Queries per-process game configuration data.", Executable: "resourcepolicyserver.dll"},

	// Event and time brokers, plus background VoIP activity.
	{UUID: mustGUID("697dcda9-3ba9-4eb2-9247-e11f1901b0d2"), Version: v(1, 0), Name: "SystemEventsBrokerEvents", Title: "System Events Broker Event Management", Description: "Creates and manages System Events Broker events.", Executable: "systemeventsbrokerserver.dll", Service: "SystemEventsBroker"},
	{UUID: mustGUID("9b008953-f195-4bf9-bde0-4471971e58ed"), Version: v(1, 0), Name: "SystemEventsBrokerQuery", Title: "System Events Broker Event Queries", Description: "Enumerates System Events Broker events and queries their data.", Executable: "systemeventsbrokerserver.dll", Service: "SystemEventsBroker"},
	{UUID: mustGUID("a500d4c6-0dd1-4543-bc0c-d5f93486eaf8"), Version: v(1, 0), Name: "TimeBrokerEvents", Title: "Time Broker Events", Description: "Enumerates and updates Time Broker events.", Executable: "timebrokerserver.dll", Service: "TimeBrokerSvc"},
	{UUID: mustGUID("d09bdeb5-6171-4a34-bfe2-06fa82652568"), Version: v(1, 0), Name: "BrokerEventManagement", Title: "Broker Event Management", Description: "Manages events through the shared Broker Library.", Executable: "BrokerLib.dll"},
	{UUID: mustGUID("fc48cd89-98d6-4628-9839-86f7a3e4161a"), Version: v(1, 0), Name: "VoIPBackgroundActivity", Title: "VoIP Background Activity", Description: "Manages background VoIP activity and call notifications.", Executable: "ACPBackgroundManagerPolicy.dll"},

	// Windows Connection Manager.
	{UUID: mustGUID("7aeb6705-3ae6-471a-882d-f39c109edc12"), Version: v(1, 0), Name: "OperatorDataPlan", Title: "Operator Data Plan", Description: "Reports mobile operator data-plan state and connection cost.", Executable: "wcmsvc.dll", Service: "Wcmsvc"},
	{UUID: mustGUID("abfb6ca3-0c5e-4734-9285-0aee72fe8d1c"), Version: v(1, 0), Name: "WindowsConnectionManager", Title: "Windows Connection Manager", Description: "Opens Connection Manager handles and enumerates network interfaces.", Executable: "wcmsvc.dll", Service: "Wcmsvc"},
	{UUID: mustGUID("b37f900a-eae4-4304-a2ab-12bb668c0188"), Version: v(1, 0), Name: "ConnectionManagerNotifications", Title: "Connection Manager Notifications", Description: "Registers for and reads Connection Manager notifications.", Executable: "wcmsvc.dll", Service: "Wcmsvc"},
	{UUID: mustGUID("b3781086-6a54-489b-91c8-51d067172ab7"), Version: v(1, 0), Name: "ConnectionManagerPowerReferences", Title: "Connection Manager Power References", Description: "Manages power handles and network interface references.", Executable: "wcmsvc.dll", Service: "Wcmsvc"},
	{UUID: mustGUID("e7f76134-9ef5-4949-a2d6-3368cc0988f3"), Version: v(1, 0), Name: "ConnectionManagerStandby", Title: "Connection Manager Standby", Description: "Handles connected standby and network quiet state.", Executable: "wcmsvc.dll", Service: "Wcmsvc"},

	// Diagnostic telemetry and print notifications.
	{UUID: mustGUID("4c9dbf19-d39e-4bb9-90ee-8f7179b20283"), Version: v(1, 0), Name: "TelemetryScenarios", Title: "Telemetry Scenarios", Description: "Queries and escalates diagnostic telemetry scenarios.", Executable: "diagtrack.dll", Service: "DiagTrack"},
	{UUID: mustGUID("e38f5360-8572-473e-b696-1b46873beeab"), Version: v(1, 0), Name: "TelemetryTenants", Title: "Telemetry Tenants", Description: "Registers diagnostic telemetry tenants and updates upload quotas.", Executable: "diagtrack.dll", Service: "DiagTrack"},
	{UUID: mustGUID("4a452661-8290-4b36-8fbe-7f4093a94978"), Version: v(1, 0), Name: "IRPCAsyncNotifyChannel", Title: "Print Asynchronous Notification Channel", Description: "Creates and uses asynchronous print notification channels.", Executable: "spoolsv.exe", Service: "Spooler"},

	// Session messaging, logon and network provider notifications.
	{UUID: mustGUID("76f226c3-ec14-4325-8a99-6a46348418af"), Version: v(1, 0), Name: "WMsg", Title: "Windows Session Messaging", Description: "Exchanges messages and reconnection updates between Windows session processes.", Pipes: []string{`\pipe\InitShutdown`}},
	{UUID: mustGUID("c9ac6db5-82b7-4e55-ae8a-e464ed7b4277"), Version: v(1, 0), Name: "SystemSessionNotifications", Title: "System Session Notifications", Description: "Dispatches connection, session creation, and screen saver notifications.", Executable: "SYSNTFY.dll", Pipes: []string{`\pipe\lsass`}},
	{UUID: mustGUID("f3f09ffd-fbcf-4291-944d-70ad6e0e73bb"), Version: v(1, 0), Name: "LogonController", Title: "Logon Controller", Description: "Controls secure display and logon-related state.", Executable: "logoncontroller.dll"},
	{UUID: mustGUID("3ca78105-a3a3-4a68-b458-1a606bab8fd6"), Version: v(1, 0), Name: "MultipleProviderNotification", Title: "Multiple Provider Notification", Description: "Coordinates interactive logon notifications for Windows network providers.", Executable: "mpnotify.exe"},

	// Identified by name only; implementing image not well-established.
	{UUID: mustGUID("c49a5a70-8a7f-4e70-ba16-1e8f1f193ef1"), Version: v(1, 0), Name: "AdhApis", Title: "Adh APIs", Description: "ADH (Application Deployment Helper) APIs."},
	{UUID: mustGUID("8337aebc-5564-46fd-bc41-7798f18d2e4b"), Version: v(1, 0), Name: "DeviceCredentialManager", Title: "Device Credential Manager RPC Interface", Description: "Device credential manager."},
	{UUID: mustGUID("4e25f4a2-21e8-40ce-b401-32050413143a"), Version: v(1, 0), Name: "DeviceCredential", Title: "Device Credential RPC Interface", Description: "Device credential interface."},
	{UUID: mustGUID("1a0d010f-1c33-432c-b0f5-8cf4e8053099"), Version: v(1, 0), Name: "IdSegSrv", Title: "IdSegSrv service", Description: "Identity segmentation service."},
	{UUID: mustGUID("880fd55e-43b9-11e0-b1a8-cf4edfd72085"), Version: v(1, 0), Name: "KAPI", Title: "KAPI Service endpoint", Description: "KAPI service endpoint."},
	{UUID: mustGUID("a111f1c5-5923-47c0-9a68-d0bafb577901"), Version: v(1, 0), Name: "NetSetup", Title: "NetSetup API", Description: "Network setup / domain-join API."},
	{UUID: mustGUID("30adc50c-5cbc-46ce-9a0e-91914789e23c"), Version: v(1, 0), Name: "NRP", Title: "NRP server endpoint", Description: "NRP server endpoint."},
	{UUID: mustGUID("c36be077-e14b-4fe9-8abc-e856ef4f048b"), Version: v(1, 0), Name: "ProxyManagerClient", Title: "Proxy Manager client server endpoint", Description: "Proxy manager (client)."},
	{UUID: mustGUID("2e6035b2-e8f1-41a7-a044-656b439c4c34"), Version: v(1, 0), Name: "ProxyManagerProvider", Title: "Proxy Manager provider server endpoint", Description: "Proxy manager (provider)."},
	{UUID: mustGUID("0b1c2170-5732-4e0e-8cd3-d9b16f3b84d7"), Version: v(0, 0), Name: "RemoteAccessCheck", Title: "RemoteAccessCheck", Description: "Remote access check interface (LSA-hosted)."},
	{UUID: mustGUID("12e65dd8-887f-41ef-91bf-8d816c42c2e7"), Version: v(1, 0), Name: "SecureDesktop", Title: "Secure Desktop LRPC interface", Description: "Secure desktop (UAC) LRPC interface."},
	{UUID: mustGUID("df4df73a-c52d-4e3a-8003-8437fdf8302a"), Version: v(0, 0), Name: "WindowManagerRPC", Title: "Window Manager RPC server", Description: "Window manager RPC interface."},
}
