package contracts_test

import (
	"testing"

	"qits.wohlben.eu/qits-integrations-golib/entitydocs"
	"qits.wohlben.eu/qits-integrations-golib/pgtest"
)

var entityDocs = entitydocs.Options{
	Units: []entitydocs.Unit{{Name: "system", Schema: "migrations"}},
	Tables: map[string]entitydocs.Marking{
		"lease": entitydocs.Domain(
			"createLease", "deleteReleasePreparer", "endLease", "execInTargetContainer",
			"getLease", "getReleasePreparer", "getTargetCapacity", "getTargetsUsage",
			"leaseLogPage", "leaseLogs", "listLeases",
			"putReleasePreparer", "refreshLease", "removeTargetContainer",
			"replaceLeaseSpec", "resizeLeaseMemory", "setLeasePriority",
			"stopTargetContainer", "targetContainerLogs",
			"targetDiskUsage", "targetVolumeSizes",
		),
		"lease_exec": entitydocs.Technical(
			"The commands qits-release ran in its leases until qits-5338. Nothing reads or writes it: it stands " +
				"for a rollback to the release before, and the next release drops it.",
		),
		"login_issue": entitydocs.Technical(
			"Once-per-case ledger of the sign-in issues this service filed at qits-projects; " +
				"the issue itself is what a person reads, and the row only tells a pass whether one is open.",
		),
		"login_issue_sighting": entitydocs.Technical(
			"Restart-durable first-sighting timestamps for absent harness logins so the " +
				"login-issues.confirm window survives service restarts without resetting (qits-4040).",
		),
		"lost_work_volume": entitydocs.Technical(
			"Tombstone of a volume left on an offline node: the node's estate reads it as a purge, " +
				"and the work volume a person reads is the work_volume row.",
		),
		"release_preparer": entitydocs.Domain(
			"createLease", "deleteReleasePreparer", "endLease", "getLease",
			"getReleasePreparer", "listLeases", "putReleasePreparer", "refreshLease",
			"replaceLeaseSpec", "resizeLeaseMemory", "setLeasePriority",
		),
		"release_request_peak": entitydocs.Technical(
			"History placement reads to size a release request; the request itself is qits-release's, " +
				"and its live volume is the work_volume row.",
		),
		"target": entitydocs.Domain(
			"addTargetMaintenanceSchedule", "cancelTargetSignIn", "checkTargetRegistration",
			"clearTargetMaintenance", "createLease", "createTarget",
			"deleteReleasePreparer", "endLease", "execInTargetContainer",
			"gcTargetBuildCache", "gcTargetImages", "gcTargetVolumes", "getLease",
			"getReleasePreparer", "getTarget", "getTargetCapacity", "getTargetSignIn",
			"getTargetsUsage", "greenlightTarget", "leaseLogPage", "leaseLogs",
			"listLeases", "listTargetMaintenanceSchedules", "listTargets", "patchTarget",
			"pauseTargetTunnel", "putReleasePreparer", "recalculateTargetSlots", "refreshLease", "registerTarget",
			"removeTargetContainer", "replaceLeaseSpec", "requestTargetHealthCheck",
			"resetTargetNodeMirror", "resizeLeaseMemory", "rotateTargetRegistrationToken",
			"setLeasePriority", "setTargetMaintenance", "startTargetSignIn",
			"stopTargetContainer", "submitTargetSignInCode", "takeTargetUsesAway", "targetAudit",
			"targetContainerLogs", "targetDiskUsage", "targetVolumeSizes",
		),
		"target_audit":         entitydocs.Domain("targetAudit"),
		"target_images_in_use": entitydocs.Domain("listImagesInUse"),
		"target_maintenance_schedule": entitydocs.Domain(
			"addTargetMaintenanceSchedule", "clearTargetMaintenance", "createTarget", "getTarget",
			"greenlightTarget", "listTargetMaintenanceSchedules", "listTargets", "patchTarget",
			"recalculateTargetSlots", "resetTargetNodeMirror", "rotateTargetRegistrationToken",
			"setTargetMaintenance",
		),
		"warm_image": entitydocs.Domain("listWarmImages"),
		"warm_image_pending_release": entitydocs.Technical(
			"Warm-images listener queue holding the newest slot image release per slot type seen during a " +
				"catch-up, moved to warm_image once the consumer reaches the head of the log (qits-4286).",
		),
		"work_volume": entitydocs.Domain(
			"getTargetCapacity", "getTargetsUsage", "holdWorkVolume",
			"listWorkVolumes", "purgeWorkVolume", "purgeWorkVolumeAsOperator",
		),
	},
}

// TestEntityDiagram keeps docs/database/system.md current.
func TestEntityDiagram(t *testing.T) {
	o := entityDocs
	o.DSN = pgtest.DSN(t)
	entitydocs.CheckDiagrams(t, o)
}

// TestEntityExposure keeps docs/entities.json current and every table marked.
func TestEntityExposure(t *testing.T) {
	o := entityDocs
	o.DSN = pgtest.DSN(t)
	entitydocs.CheckExposure(t, o)
}
