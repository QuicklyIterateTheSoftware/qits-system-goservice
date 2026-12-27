package server

import (
	"context"

	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
)

// The operations of docs/openapi.yml, each with the refusals it may answer.

func (s *Server) ListLeases(ctx context.Context, call apigen.ListLeasesCall) (apigen.ListLeasesAnswer, error) {
	return refusals[apigen.ListLeasesAnswer]{400: apigen.ListLeases400, 403: apigen.ListLeases403, 404: apigen.ListLeases404}.of(s.handleListLeases(ctx, call))
}

func (s *Server) CreateLease(ctx context.Context, call apigen.CreateLeaseCall) (apigen.CreateLeaseAnswer, error) {
	return refusals[apigen.CreateLeaseAnswer]{400: apigen.CreateLease400, 403: apigen.CreateLease403, 404: apigen.CreateLease404, 409: apigen.CreateLease409}.of(s.handleCreateLease(ctx, call))
}

func (s *Server) EndLease(ctx context.Context, call apigen.EndLeaseCall) (apigen.EndLeaseAnswer, error) {
	return refusals[apigen.EndLeaseAnswer]{400: apigen.EndLease400, 403: apigen.EndLease403, 404: apigen.EndLease404}.of(s.handleEndLease(ctx, call))
}

func (s *Server) GetLease(ctx context.Context, call apigen.GetLeaseCall) (apigen.GetLeaseAnswer, error) {
	return refusals[apigen.GetLeaseAnswer]{403: apigen.GetLease403, 404: apigen.GetLease404}.of(s.handleGetLease(ctx, call))
}

func (s *Server) ListLeaseExecs(ctx context.Context, call apigen.ListLeaseExecsCall) (apigen.ListLeaseExecsAnswer, error) {
	return refusals[apigen.ListLeaseExecsAnswer]{400: apigen.ListLeaseExecs400, 403: apigen.ListLeaseExecs403, 404: apigen.ListLeaseExecs404, 504: apigen.ListLeaseExecs504}.of(s.handleListLeaseExecs(ctx, call))
}

func (s *Server) StartLeaseExec(ctx context.Context, call apigen.StartLeaseExecCall) (apigen.StartLeaseExecAnswer, error) {
	return refusals[apigen.StartLeaseExecAnswer]{400: apigen.StartLeaseExec400, 403: apigen.StartLeaseExec403, 404: apigen.StartLeaseExec404, 409: apigen.StartLeaseExec409, 502: apigen.StartLeaseExec502, 504: apigen.StartLeaseExec504}.of(s.handleStartLeaseExec(ctx, call))
}

func (s *Server) GetLeaseExec(ctx context.Context, call apigen.GetLeaseExecCall) (apigen.GetLeaseExecAnswer, error) {
	return refusals[apigen.GetLeaseExecAnswer]{403: apigen.GetLeaseExec403, 404: apigen.GetLeaseExec404, 504: apigen.GetLeaseExec504}.of(s.handleGetLeaseExec(ctx, call))
}

func (s *Server) CancelLeaseExec(ctx context.Context, call apigen.CancelLeaseExecCall) (apigen.CancelLeaseExecAnswer, error) {
	return refusals[apigen.CancelLeaseExecAnswer]{403: apigen.CancelLeaseExec403, 404: apigen.CancelLeaseExec404, 409: apigen.CancelLeaseExec409, 502: apigen.CancelLeaseExec502, 504: apigen.CancelLeaseExec504}.of(s.handleCancelLeaseExec(ctx, call))
}

func (s *Server) LeaseExecLogPage(ctx context.Context, call apigen.LeaseExecLogPageCall) (apigen.LeaseExecLogPageAnswer, error) {
	return refusals[apigen.LeaseExecLogPageAnswer]{400: apigen.LeaseExecLogPage400, 403: apigen.LeaseExecLogPage403, 404: apigen.LeaseExecLogPage404, 409: apigen.LeaseExecLogPage409, 502: apigen.LeaseExecLogPage502, 504: apigen.LeaseExecLogPage504}.of(s.handleLeaseExecLogPage(ctx, call))
}

func (s *Server) BeginLeaseImageBuild(ctx context.Context, call apigen.BeginLeaseImageBuildCall) (apigen.BeginLeaseImageBuildAnswer, error) {
	return refusals[apigen.BeginLeaseImageBuildAnswer]{400: apigen.BeginLeaseImageBuild400, 403: apigen.BeginLeaseImageBuild403, 404: apigen.BeginLeaseImageBuild404, 409: apigen.BeginLeaseImageBuild409, 502: apigen.BeginLeaseImageBuild502, 504: apigen.BeginLeaseImageBuild504}.of(s.handleBeginLeaseImageBuild(ctx, call))
}

func (s *Server) EndLeaseImageBuild(ctx context.Context, call apigen.EndLeaseImageBuildCall) (apigen.EndLeaseImageBuildAnswer, error) {
	return refusals[apigen.EndLeaseImageBuildAnswer]{400: apigen.EndLeaseImageBuild400, 403: apigen.EndLeaseImageBuild403, 404: apigen.EndLeaseImageBuild404, 409: apigen.EndLeaseImageBuild409, 502: apigen.EndLeaseImageBuild502, 504: apigen.EndLeaseImageBuild504}.of(s.handleEndLeaseImageBuild(ctx, call))
}

func (s *Server) LeaseLogPage(ctx context.Context, call apigen.LeaseLogPageCall) (apigen.LeaseLogPageAnswer, error) {
	return refusals[apigen.LeaseLogPageAnswer]{400: apigen.LeaseLogPage400, 403: apigen.LeaseLogPage403, 404: apigen.LeaseLogPage404, 409: apigen.LeaseLogPage409, 502: apigen.LeaseLogPage502, 504: apigen.LeaseLogPage504}.of(s.handleLeaseLogPage(ctx, call))
}

func (s *Server) ResizeLeaseMemory(ctx context.Context, call apigen.ResizeLeaseMemoryCall) (apigen.ResizeLeaseMemoryAnswer, error) {
	return refusals[apigen.ResizeLeaseMemoryAnswer]{400: apigen.ResizeLeaseMemory400, 403: apigen.ResizeLeaseMemory403, 404: apigen.ResizeLeaseMemory404, 409: apigen.ResizeLeaseMemory409}.of(s.handleResizeLease(ctx, call))
}

func (s *Server) SetLeasePriority(ctx context.Context, call apigen.SetLeasePriorityCall) (apigen.SetLeasePriorityAnswer, error) {
	return refusals[apigen.SetLeasePriorityAnswer]{400: apigen.SetLeasePriority400, 403: apigen.SetLeasePriority403, 404: apigen.SetLeasePriority404, 409: apigen.SetLeasePriority409}.of(s.handleReprioritizeLease(ctx, call))
}

func (s *Server) RefreshLease(ctx context.Context, call apigen.RefreshLeaseCall) (apigen.RefreshLeaseAnswer, error) {
	return refusals[apigen.RefreshLeaseAnswer]{400: apigen.RefreshLease400, 403: apigen.RefreshLease403, 404: apigen.RefreshLease404, 409: apigen.RefreshLease409}.of(s.handleRefreshLease(ctx, call))
}

func (s *Server) ReplaceLeaseSpec(ctx context.Context, call apigen.ReplaceLeaseSpecCall) (apigen.ReplaceLeaseSpecAnswer, error) {
	return refusals[apigen.ReplaceLeaseSpecAnswer]{400: apigen.ReplaceLeaseSpec400, 403: apigen.ReplaceLeaseSpec403, 404: apigen.ReplaceLeaseSpec404, 409: apigen.ReplaceLeaseSpec409}.of(s.handleReplaceLeaseSpec(ctx, call))
}

func (s *Server) ListNodeContainers(ctx context.Context, call apigen.ListNodeContainersCall) (apigen.ListNodeContainersAnswer, error) {
	return refusals[apigen.ListNodeContainersAnswer]{403: apigen.ListNodeContainers403, 409: apigen.ListNodeContainers409, 503: apigen.ListNodeContainers503}.of(s.handleNodeContainers(ctx, call))
}

func (s *Server) GetNodeContainer(ctx context.Context, call apigen.GetNodeContainerCall) (apigen.GetNodeContainerAnswer, error) {
	return refusals[apigen.GetNodeContainerAnswer]{400: apigen.GetNodeContainer400, 403: apigen.GetNodeContainer403, 404: apigen.GetNodeContainer404, 409: apigen.GetNodeContainer409, 503: apigen.GetNodeContainer503}.of(s.handleNodeContainer(ctx, call))
}

func (s *Server) GetContainerLogs(ctx context.Context, call apigen.GetContainerLogsCall) (apigen.GetContainerLogsAnswer, error) {
	return refusals[apigen.GetContainerLogsAnswer]{400: apigen.GetContainerLogs400, 403: apigen.GetContainerLogs403, 404: apigen.GetContainerLogs404, 409: apigen.GetContainerLogs409, 503: apigen.GetContainerLogs503}.of(s.handleNodeContainerLogs(ctx, call))
}

func (s *Server) ListNodeImages(ctx context.Context, call apigen.ListNodeImagesCall) (apigen.ListNodeImagesAnswer, error) {
	return refusals[apigen.ListNodeImagesAnswer]{403: apigen.ListNodeImages403, 409: apigen.ListNodeImages409, 503: apigen.ListNodeImages503}.of(s.handleNodeImages(ctx, call))
}

func (s *Server) ListNodeNetworks(ctx context.Context, call apigen.ListNodeNetworksCall) (apigen.ListNodeNetworksAnswer, error) {
	return refusals[apigen.ListNodeNetworksAnswer]{403: apigen.ListNodeNetworks403, 409: apigen.ListNodeNetworks409, 503: apigen.ListNodeNetworks503}.of(s.handleNodeNetworks(ctx, call))
}

func (s *Server) ListNodeVolumes(ctx context.Context, call apigen.ListNodeVolumesCall) (apigen.ListNodeVolumesAnswer, error) {
	return refusals[apigen.ListNodeVolumesAnswer]{403: apigen.ListNodeVolumes403, 409: apigen.ListNodeVolumes409, 503: apigen.ListNodeVolumes503}.of(s.handleNodeVolumes(ctx, call))
}

func (s *Server) GetOverview(ctx context.Context, call apigen.GetOverviewCall) (apigen.GetOverviewAnswer, error) {
	return refusals[apigen.GetOverviewAnswer]{403: apigen.GetOverview403, 503: apigen.GetOverview503}.of(s.handleOverview(ctx, call))
}

func (s *Server) ListRunnerImagePins(ctx context.Context, call apigen.ListRunnerImagePinsCall) (apigen.ListRunnerImagePinsAnswer, error) {
	return refusals[apigen.ListRunnerImagePinsAnswer]{400: apigen.ListRunnerImagePins400, 403: apigen.ListRunnerImagePins403}.of(s.handleRunnerImagePins(ctx, call))
}

func (s *Server) ListImagesInUse(ctx context.Context, call apigen.ListImagesInUseCall) (apigen.ListImagesInUseAnswer, error) {
	return refusals[apigen.ListImagesInUseAnswer]{400: apigen.ListImagesInUse400, 403: apigen.ListImagesInUse403, 503: apigen.ListImagesInUse503}.of(s.handleImagesInUse(ctx, call))
}

func (s *Server) DeleteReleasePreparer(ctx context.Context, call apigen.DeleteReleasePreparerCall) (apigen.DeleteReleasePreparerAnswer, error) {
	return refusals[apigen.DeleteReleasePreparerAnswer]{400: apigen.DeleteReleasePreparer400, 403: apigen.DeleteReleasePreparer403, 404: apigen.DeleteReleasePreparer404}.of(s.handleDeleteReleasePreparer(ctx, call))
}

func (s *Server) GetReleasePreparer(ctx context.Context, call apigen.GetReleasePreparerCall) (apigen.GetReleasePreparerAnswer, error) {
	return refusals[apigen.GetReleasePreparerAnswer]{403: apigen.GetReleasePreparer403}.of(s.handleGetReleasePreparer(ctx, call))
}

func (s *Server) PutReleasePreparer(ctx context.Context, call apigen.PutReleasePreparerCall) (apigen.PutReleasePreparerAnswer, error) {
	return refusals[apigen.PutReleasePreparerAnswer]{400: apigen.PutReleasePreparer400, 403: apigen.PutReleasePreparer403, 404: apigen.PutReleasePreparer404}.of(s.handlePutReleasePreparer(ctx, call))
}

func (s *Server) ListSwarmConfigs(ctx context.Context, call apigen.ListSwarmConfigsCall) (apigen.ListSwarmConfigsAnswer, error) {
	return refusals[apigen.ListSwarmConfigsAnswer]{403: apigen.ListSwarmConfigs403, 503: apigen.ListSwarmConfigs503}.of(s.handleSwarmConfigs(ctx, call))
}

func (s *Server) GetSwarmConfig(ctx context.Context, call apigen.GetSwarmConfigCall) (apigen.GetSwarmConfigAnswer, error) {
	return refusals[apigen.GetSwarmConfigAnswer]{400: apigen.GetSwarmConfig400, 403: apigen.GetSwarmConfig403, 404: apigen.GetSwarmConfig404, 503: apigen.GetSwarmConfig503}.of(s.handleSwarmConfig(ctx, call))
}

func (s *Server) ListSwarmNodes(ctx context.Context, call apigen.ListSwarmNodesCall) (apigen.ListSwarmNodesAnswer, error) {
	return refusals[apigen.ListSwarmNodesAnswer]{403: apigen.ListSwarmNodes403, 503: apigen.ListSwarmNodes503}.of(s.handleSwarmNodes(ctx, call))
}

func (s *Server) GetSwarmNode(ctx context.Context, call apigen.GetSwarmNodeCall) (apigen.GetSwarmNodeAnswer, error) {
	return refusals[apigen.GetSwarmNodeAnswer]{400: apigen.GetSwarmNode400, 403: apigen.GetSwarmNode403, 404: apigen.GetSwarmNode404, 503: apigen.GetSwarmNode503}.of(s.handleSwarmNode(ctx, call))
}

func (s *Server) ListSwarmNodeTasks(ctx context.Context, call apigen.ListSwarmNodeTasksCall) (apigen.ListSwarmNodeTasksAnswer, error) {
	return refusals[apigen.ListSwarmNodeTasksAnswer]{400: apigen.ListSwarmNodeTasks400, 403: apigen.ListSwarmNodeTasks403, 404: apigen.ListSwarmNodeTasks404, 503: apigen.ListSwarmNodeTasks503}.of(s.handleSwarmNodeTasks(ctx, call))
}

func (s *Server) ListSwarmSecrets(ctx context.Context, call apigen.ListSwarmSecretsCall) (apigen.ListSwarmSecretsAnswer, error) {
	return refusals[apigen.ListSwarmSecretsAnswer]{403: apigen.ListSwarmSecrets403, 503: apigen.ListSwarmSecrets503}.of(s.handleSwarmSecrets(ctx, call))
}

func (s *Server) ListSwarmServices(ctx context.Context, call apigen.ListSwarmServicesCall) (apigen.ListSwarmServicesAnswer, error) {
	return refusals[apigen.ListSwarmServicesAnswer]{403: apigen.ListSwarmServices403, 503: apigen.ListSwarmServices503}.of(s.handleSwarmServices(ctx, call))
}

func (s *Server) GetSwarmService(ctx context.Context, call apigen.GetSwarmServiceCall) (apigen.GetSwarmServiceAnswer, error) {
	return refusals[apigen.GetSwarmServiceAnswer]{400: apigen.GetSwarmService400, 403: apigen.GetSwarmService403, 404: apigen.GetSwarmService404, 503: apigen.GetSwarmService503}.of(s.handleSwarmService(ctx, call))
}

func (s *Server) ListTargets(ctx context.Context, call apigen.ListTargetsCall) (apigen.ListTargetsAnswer, error) {
	return refusals[apigen.ListTargetsAnswer]{400: apigen.ListTargets400, 403: apigen.ListTargets403}.of(s.handleListTargets(ctx, call))
}

func (s *Server) CreateTarget(ctx context.Context, call apigen.CreateTargetCall) (apigen.CreateTargetAnswer, error) {
	return refusals[apigen.CreateTargetAnswer]{400: apigen.CreateTarget400, 403: apigen.CreateTarget403, 409: apigen.CreateTarget409, 502: apigen.CreateTarget502, 503: apigen.CreateTarget503}.of(s.handleCreateTarget(ctx, call))
}

func (s *Server) GetTargetCapacity(ctx context.Context, call apigen.GetTargetCapacityCall) (apigen.GetTargetCapacityAnswer, error) {
	return refusals[apigen.GetTargetCapacityAnswer]{400: apigen.GetTargetCapacity400, 403: apigen.GetTargetCapacity403}.of(s.handleTargetsCapacity(ctx, call))
}

func (s *Server) GetTargetsUsage(ctx context.Context, call apigen.GetTargetsUsageCall) (apigen.GetTargetsUsageAnswer, error) {
	return refusals[apigen.GetTargetsUsageAnswer]{403: apigen.GetTargetsUsage403}.of(s.handleTargetsUsage(ctx, call))
}

func (s *Server) ListWarmImages(ctx context.Context, call apigen.ListWarmImagesCall) (apigen.ListWarmImagesAnswer, error) {
	return refusals[apigen.ListWarmImagesAnswer]{403: apigen.ListWarmImages403}.of(s.handleWarmImages(ctx, call))
}

func (s *Server) DeleteTarget(ctx context.Context, call apigen.DeleteTargetCall) (apigen.DeleteTargetAnswer, error) {
	return refusals[apigen.DeleteTargetAnswer]{403: apigen.DeleteTarget403, 404: apigen.DeleteTarget404, 409: apigen.DeleteTarget409}.of(s.handleDeleteTarget(ctx, call))
}

func (s *Server) GetTarget(ctx context.Context, call apigen.GetTargetCall) (apigen.GetTargetAnswer, error) {
	return refusals[apigen.GetTargetAnswer]{400: apigen.GetTarget400, 403: apigen.GetTarget403, 404: apigen.GetTarget404}.of(s.handleGetTarget(ctx, call))
}

func (s *Server) PatchTarget(ctx context.Context, call apigen.PatchTargetCall) (apigen.PatchTargetAnswer, error) {
	return refusals[apigen.PatchTargetAnswer]{400: apigen.PatchTarget400, 403: apigen.PatchTarget403, 404: apigen.PatchTarget404, 409: apigen.PatchTarget409, 502: apigen.PatchTarget502, 503: apigen.PatchTarget503}.of(s.handlePatchTarget(ctx, call))
}

func (s *Server) TargetAudit(ctx context.Context, call apigen.TargetAuditCall) (apigen.TargetAuditAnswer, error) {
	return refusals[apigen.TargetAuditAnswer]{403: apigen.TargetAudit403, 404: apigen.TargetAudit404}.of(s.handleTargetDockerAudit(ctx, call))
}

func (s *Server) ListTargetContainers(ctx context.Context, call apigen.ListTargetContainersCall) (apigen.ListTargetContainersAnswer, error) {
	return refusals[apigen.ListTargetContainersAnswer]{403: apigen.ListTargetContainers403, 404: apigen.ListTargetContainers404, 409: apigen.ListTargetContainers409, 502: apigen.ListTargetContainers502, 504: apigen.ListTargetContainers504}.of(s.handleTargetDockerContainers(ctx, call))
}

func (s *Server) RemoveTargetContainer(ctx context.Context, call apigen.RemoveTargetContainerCall) (apigen.RemoveTargetContainerAnswer, error) {
	return refusals[apigen.RemoveTargetContainerAnswer]{403: apigen.RemoveTargetContainer403, 404: apigen.RemoveTargetContainer404, 409: apigen.RemoveTargetContainer409, 502: apigen.RemoveTargetContainer502, 504: apigen.RemoveTargetContainer504}.of(s.handleTargetDockerContainerRemove(ctx, call))
}

func (s *Server) InspectTargetContainer(ctx context.Context, call apigen.InspectTargetContainerCall) (apigen.InspectTargetContainerAnswer, error) {
	return refusals[apigen.InspectTargetContainerAnswer]{403: apigen.InspectTargetContainer403, 404: apigen.InspectTargetContainer404, 409: apigen.InspectTargetContainer409, 502: apigen.InspectTargetContainer502, 504: apigen.InspectTargetContainer504}.of(s.handleTargetDockerInspectContainer(ctx, call))
}

func (s *Server) ExecInTargetContainer(ctx context.Context, call apigen.ExecInTargetContainerCall) (apigen.ExecInTargetContainerAnswer, error) {
	return refusals[apigen.ExecInTargetContainerAnswer]{400: apigen.ExecInTargetContainer400, 403: apigen.ExecInTargetContainer403, 404: apigen.ExecInTargetContainer404, 409: apigen.ExecInTargetContainer409, 502: apigen.ExecInTargetContainer502, 504: apigen.ExecInTargetContainer504}.of(s.handleTargetDockerContainerExec(ctx, call))
}

func (s *Server) StopTargetContainer(ctx context.Context, call apigen.StopTargetContainerCall) (apigen.StopTargetContainerAnswer, error) {
	return refusals[apigen.StopTargetContainerAnswer]{403: apigen.StopTargetContainer403, 404: apigen.StopTargetContainer404, 409: apigen.StopTargetContainer409, 502: apigen.StopTargetContainer502, 504: apigen.StopTargetContainer504}.of(s.handleTargetDockerContainerStop(ctx, call))
}

func (s *Server) TargetDiskUsage(ctx context.Context, call apigen.TargetDiskUsageCall) (apigen.TargetDiskUsageAnswer, error) {
	return refusals[apigen.TargetDiskUsageAnswer]{403: apigen.TargetDiskUsage403, 404: apigen.TargetDiskUsage404, 409: apigen.TargetDiskUsage409, 502: apigen.TargetDiskUsage502, 504: apigen.TargetDiskUsage504}.of(s.handleTargetDockerDiskUsage(ctx, call))
}

func (s *Server) TargetVolumeSizes(ctx context.Context, call apigen.TargetVolumeSizesCall) (apigen.TargetVolumeSizesAnswer, error) {
	return refusals[apigen.TargetVolumeSizesAnswer]{403: apigen.TargetVolumeSizes403, 404: apigen.TargetVolumeSizes404, 409: apigen.TargetVolumeSizes409, 502: apigen.TargetVolumeSizes502, 504: apigen.TargetVolumeSizes504}.of(s.handleTargetDockerVolumeSizes(ctx, call))
}

func (s *Server) ListTargetVolumes(ctx context.Context, call apigen.ListTargetVolumesCall) (apigen.ListTargetVolumesAnswer, error) {
	return refusals[apigen.ListTargetVolumesAnswer]{403: apigen.ListTargetVolumes403, 404: apigen.ListTargetVolumes404, 409: apigen.ListTargetVolumes409, 502: apigen.ListTargetVolumes502, 504: apigen.ListTargetVolumes504}.of(s.handleTargetDockerVolumes(ctx, call))
}

func (s *Server) InspectTargetVolume(ctx context.Context, call apigen.InspectTargetVolumeCall) (apigen.InspectTargetVolumeAnswer, error) {
	return refusals[apigen.InspectTargetVolumeAnswer]{403: apigen.InspectTargetVolume403, 404: apigen.InspectTargetVolume404, 409: apigen.InspectTargetVolume409, 502: apigen.InspectTargetVolume502, 504: apigen.InspectTargetVolume504}.of(s.handleTargetDockerInspectVolume(ctx, call))
}

func (s *Server) GreenlightTarget(ctx context.Context, call apigen.GreenlightTargetCall) (apigen.GreenlightTargetAnswer, error) {
	return refusals[apigen.GreenlightTargetAnswer]{400: apigen.GreenlightTarget400, 403: apigen.GreenlightTarget403, 404: apigen.GreenlightTarget404}.of(s.handleGreenlightTarget(ctx, call))
}

func (s *Server) GetTargetHealth(ctx context.Context, call apigen.GetTargetHealthCall) (apigen.GetTargetHealthAnswer, error) {
	return refusals[apigen.GetTargetHealthAnswer]{403: apigen.GetTargetHealth403, 404: apigen.GetTargetHealth404}.of(s.handleGetTargetHealth(ctx, call))
}

func (s *Server) RequestTargetHealthCheck(ctx context.Context, call apigen.RequestTargetHealthCheckCall) (apigen.RequestTargetHealthCheckAnswer, error) {
	return refusals[apigen.RequestTargetHealthCheckAnswer]{403: apigen.RequestTargetHealthCheck403, 404: apigen.RequestTargetHealthCheck404, 409: apigen.RequestTargetHealthCheck409}.of(s.handleTriggerHealthCheck(ctx, call))
}

func (s *Server) RequestTargetLoginCheck(ctx context.Context, call apigen.RequestTargetLoginCheckCall) (apigen.RequestTargetLoginCheckAnswer, error) {
	return refusals[apigen.RequestTargetLoginCheckAnswer]{403: apigen.RequestTargetLoginCheck403, 404: apigen.RequestTargetLoginCheck404, 409: apigen.RequestTargetLoginCheck409}.of(s.handleLoginCheck(ctx, call))
}

func (s *Server) ClearTargetMaintenance(ctx context.Context, call apigen.ClearTargetMaintenanceCall) (apigen.ClearTargetMaintenanceAnswer, error) {
	return refusals[apigen.ClearTargetMaintenanceAnswer]{400: apigen.ClearTargetMaintenance400, 403: apigen.ClearTargetMaintenance403, 404: apigen.ClearTargetMaintenance404}.of(s.handleClearTargetMaintenance(ctx, call))
}

func (s *Server) SetTargetMaintenance(ctx context.Context, call apigen.SetTargetMaintenanceCall) (apigen.SetTargetMaintenanceAnswer, error) {
	return refusals[apigen.SetTargetMaintenanceAnswer]{400: apigen.SetTargetMaintenance400, 403: apigen.SetTargetMaintenance403, 404: apigen.SetTargetMaintenance404}.of(s.handleSetTargetMaintenance(ctx, call))
}

func (s *Server) ListTargetMaintenanceSchedules(ctx context.Context, call apigen.ListTargetMaintenanceSchedulesCall) (apigen.ListTargetMaintenanceSchedulesAnswer, error) {
	return refusals[apigen.ListTargetMaintenanceSchedulesAnswer]{403: apigen.ListTargetMaintenanceSchedules403, 404: apigen.ListTargetMaintenanceSchedules404}.of(s.handleListTargetMaintenanceSchedules(ctx, call))
}

func (s *Server) AddTargetMaintenanceSchedule(ctx context.Context, call apigen.AddTargetMaintenanceScheduleCall) (apigen.AddTargetMaintenanceScheduleAnswer, error) {
	return refusals[apigen.AddTargetMaintenanceScheduleAnswer]{400: apigen.AddTargetMaintenanceSchedule400, 403: apigen.AddTargetMaintenanceSchedule403, 404: apigen.AddTargetMaintenanceSchedule404}.of(s.handleAddTargetMaintenanceSchedule(ctx, call))
}

func (s *Server) RemoveTargetMaintenanceSchedule(ctx context.Context, call apigen.RemoveTargetMaintenanceScheduleCall) (apigen.RemoveTargetMaintenanceScheduleAnswer, error) {
	return refusals[apigen.RemoveTargetMaintenanceScheduleAnswer]{400: apigen.RemoveTargetMaintenanceSchedule400, 403: apigen.RemoveTargetMaintenanceSchedule403, 404: apigen.RemoveTargetMaintenanceSchedule404}.of(s.handleRemoveTargetMaintenanceSchedule(ctx, call))
}

func (s *Server) ResetTargetNodeMirror(ctx context.Context, call apigen.ResetTargetNodeMirrorCall) (apigen.ResetTargetNodeMirrorAnswer, error) {
	return refusals[apigen.ResetTargetNodeMirrorAnswer]{400: apigen.ResetTargetNodeMirror400, 403: apigen.ResetTargetNodeMirror403, 404: apigen.ResetTargetNodeMirror404}.of(s.handleResetNodeMirror(ctx, call))
}

func (s *Server) RegisterTarget(ctx context.Context, call apigen.RegisterTargetCall) (apigen.RegisterTargetAnswer, error) {
	return refusals[apigen.RegisterTargetAnswer]{400: apigen.RegisterTarget400, 403: apigen.RegisterTarget403, 404: apigen.RegisterTarget404, 409: apigen.RegisterTarget409, 502: apigen.RegisterTarget502, 503: apigen.RegisterTarget503}.of(s.handleRegisterTarget(ctx, call))
}

func (s *Server) CheckTargetRegistration(ctx context.Context, call apigen.CheckTargetRegistrationCall) (apigen.CheckTargetRegistrationAnswer, error) {
	return refusals[apigen.CheckTargetRegistrationAnswer]{400: apigen.CheckTargetRegistration400, 403: apigen.CheckTargetRegistration403, 404: apigen.CheckTargetRegistration404}.of(s.handleRegistrationCheck(ctx, call))
}

func (s *Server) RotateTargetRegistrationToken(ctx context.Context, call apigen.RotateTargetRegistrationTokenCall) (apigen.RotateTargetRegistrationTokenAnswer, error) {
	return refusals[apigen.RotateTargetRegistrationTokenAnswer]{400: apigen.RotateTargetRegistrationToken400, 403: apigen.RotateTargetRegistrationToken403, 404: apigen.RotateTargetRegistrationToken404, 409: apigen.RotateTargetRegistrationToken409, 502: apigen.RotateTargetRegistrationToken502, 503: apigen.RotateTargetRegistrationToken503}.of(s.handleRotateRegistrationToken(ctx, call))
}

func (s *Server) ClearTargetRunnerImage(ctx context.Context, call apigen.ClearTargetRunnerImageCall) (apigen.ClearTargetRunnerImageAnswer, error) {
	return refusals[apigen.ClearTargetRunnerImageAnswer]{400: apigen.ClearTargetRunnerImage400, 403: apigen.ClearTargetRunnerImage403, 404: apigen.ClearTargetRunnerImage404}.of(s.handleClearTargetRunnerImage(ctx, call))
}

func (s *Server) SetTargetRunnerImage(ctx context.Context, call apigen.SetTargetRunnerImageCall) (apigen.SetTargetRunnerImageAnswer, error) {
	return refusals[apigen.SetTargetRunnerImageAnswer]{400: apigen.SetTargetRunnerImage400, 403: apigen.SetTargetRunnerImage403, 404: apigen.SetTargetRunnerImage404, 422: apigen.SetTargetRunnerImage422, 503: apigen.SetTargetRunnerImage503}.of(s.handleSetTargetRunnerImage(ctx, call))
}

func (s *Server) ClearTargetMirrorImage(ctx context.Context, call apigen.ClearTargetMirrorImageCall) (apigen.ClearTargetMirrorImageAnswer, error) {
	return refusals[apigen.ClearTargetMirrorImageAnswer]{400: apigen.ClearTargetMirrorImage400, 403: apigen.ClearTargetMirrorImage403, 404: apigen.ClearTargetMirrorImage404}.of(s.handleClearTargetMirrorImage(ctx, call))
}

func (s *Server) SetTargetMirrorImage(ctx context.Context, call apigen.SetTargetMirrorImageCall) (apigen.SetTargetMirrorImageAnswer, error) {
	return refusals[apigen.SetTargetMirrorImageAnswer]{400: apigen.SetTargetMirrorImage400, 403: apigen.SetTargetMirrorImage403, 404: apigen.SetTargetMirrorImage404, 422: apigen.SetTargetMirrorImage422, 503: apigen.SetTargetMirrorImage503}.of(s.handleSetTargetMirrorImage(ctx, call))
}

func (s *Server) StartTargetSignIn(ctx context.Context, call apigen.StartTargetSignInCall) (apigen.StartTargetSignInAnswer, error) {
	return refusals[apigen.StartTargetSignInAnswer]{400: apigen.StartTargetSignIn400, 403: apigen.StartTargetSignIn403, 404: apigen.StartTargetSignIn404, 409: apigen.StartTargetSignIn409}.of(s.handleStartSignIn(ctx, call))
}

func (s *Server) CancelTargetSignIn(ctx context.Context, call apigen.CancelTargetSignInCall) (apigen.CancelTargetSignInAnswer, error) {
	return refusals[apigen.CancelTargetSignInAnswer]{403: apigen.CancelTargetSignIn403, 404: apigen.CancelTargetSignIn404}.of(s.handleCancelSignIn(ctx, call))
}

func (s *Server) GetTargetSignIn(ctx context.Context, call apigen.GetTargetSignInCall) (apigen.GetTargetSignInAnswer, error) {
	return refusals[apigen.GetTargetSignInAnswer]{403: apigen.GetTargetSignIn403, 404: apigen.GetTargetSignIn404}.of(s.handleGetSignIn(ctx, call))
}

func (s *Server) SubmitTargetSignInCode(ctx context.Context, call apigen.SubmitTargetSignInCodeCall) (apigen.SubmitTargetSignInCodeAnswer, error) {
	return refusals[apigen.SubmitTargetSignInCodeAnswer]{400: apigen.SubmitTargetSignInCode400, 403: apigen.SubmitTargetSignInCode403, 404: apigen.SubmitTargetSignInCode404, 409: apigen.SubmitTargetSignInCode409}.of(s.handleSignInCode(ctx, call))
}

func (s *Server) RecalculateTargetSlots(ctx context.Context, call apigen.RecalculateTargetSlotsCall) (apigen.RecalculateTargetSlotsAnswer, error) {
	return refusals[apigen.RecalculateTargetSlotsAnswer]{400: apigen.RecalculateTargetSlots400, 403: apigen.RecalculateTargetSlots403, 404: apigen.RecalculateTargetSlots404}.of(s.handleRecalculateSlots(ctx, call))
}

func (s *Server) ListTerminals(ctx context.Context, call apigen.ListTerminalsCall) (apigen.ListTerminalsAnswer, error) {
	return refusals[apigen.ListTerminalsAnswer]{403: apigen.ListTerminals403}.of(s.handleListTerminals(ctx, call))
}

func (s *Server) OpenTerminal(ctx context.Context, call apigen.OpenTerminalCall) (apigen.OpenTerminalAnswer, error) {
	return refusals[apigen.OpenTerminalAnswer]{400: apigen.OpenTerminal400, 403: apigen.OpenTerminal403, 404: apigen.OpenTerminal404, 409: apigen.OpenTerminal409, 503: apigen.OpenTerminal503}.of(s.handleOpenTerminal(ctx, call))
}

func (s *Server) CloseTerminal(ctx context.Context, call apigen.CloseTerminalCall) (apigen.CloseTerminalAnswer, error) {
	return refusals[apigen.CloseTerminalAnswer]{403: apigen.CloseTerminal403, 404: apigen.CloseTerminal404}.of(s.handleCloseTerminal(ctx, call))
}

func (s *Server) ListWorkVolumes(ctx context.Context, call apigen.ListWorkVolumesCall) (apigen.ListWorkVolumesAnswer, error) {
	return refusals[apigen.ListWorkVolumesAnswer]{403: apigen.ListWorkVolumes403, 404: apigen.ListWorkVolumes404}.of(s.handleListWorkVolumes(ctx, call))
}

func (s *Server) PurgeWorkVolumeAsOperator(ctx context.Context, call apigen.PurgeWorkVolumeAsOperatorCall) (apigen.PurgeWorkVolumeAsOperatorAnswer, error) {
	return refusals[apigen.PurgeWorkVolumeAsOperatorAnswer]{400: apigen.PurgeWorkVolumeAsOperator400, 403: apigen.PurgeWorkVolumeAsOperator403, 404: apigen.PurgeWorkVolumeAsOperator404, 409: apigen.PurgeWorkVolumeAsOperator409}.of(s.handlePurgeOperatorWorkVolume(ctx, call))
}

func (s *Server) PurgeWorkVolume(ctx context.Context, call apigen.PurgeWorkVolumeCall) (apigen.PurgeWorkVolumeAnswer, error) {
	return refusals[apigen.PurgeWorkVolumeAnswer]{400: apigen.PurgeWorkVolume400, 403: apigen.PurgeWorkVolume403, 404: apigen.PurgeWorkVolume404, 409: apigen.PurgeWorkVolume409}.of(s.handlePurgeOwnWorkVolume(ctx, call))
}

func (s *Server) HoldWorkVolume(ctx context.Context, call apigen.HoldWorkVolumeCall) (apigen.HoldWorkVolumeAnswer, error) {
	return refusals[apigen.HoldWorkVolumeAnswer]{400: apigen.HoldWorkVolume400, 403: apigen.HoldWorkVolume403, 404: apigen.HoldWorkVolume404, 409: apigen.HoldWorkVolume409}.of(s.handleHoldWorkVolume(ctx, call))
}
