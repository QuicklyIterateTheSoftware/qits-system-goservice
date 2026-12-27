package targets

import "sync"

// LeaseToUpdateParams lets the external tests write a lease row back as the service does.
var LeaseToUpdateParams = leaseToUpdateParams

// LiveReads is how often the leases were read for the live stream.
func (s *Service) LiveReads() int64 { return s.live.Load().reads.Load() }

// Placing are the locks of what places work on a target: an allocation pass, and a release's admission.
func (s *Service) Placing() map[string]sync.Locker {
	return map[string]sync.Locker{"a pass": &s.allocMu, "an admission": &s.releaseAdmitMu}
}
