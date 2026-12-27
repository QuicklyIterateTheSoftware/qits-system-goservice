package targets

// LeaseToUpdateParams lets the external tests write a lease row back as the service does.
var LeaseToUpdateParams = leaseToUpdateParams

// LiveReads is how often the leases were read for the live stream.
func (s *Service) LiveReads() int64 { return s.live.Load().reads.Load() }
