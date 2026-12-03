package pipeline

import (
	"fmt"
	"time"

	"github.com/team-redbull/herzi/internal/kube"
	"k8s.io/apimachinery/pkg/labels"
)

// RetireStep is what an Agent's own state asks of the retirer, before any hub observation.
type RetireStep int

const (
	RetireNothing RetireStep = iota
	RetireLabel
	RetireCandidate
)

// Retirement labels a bound Agent whatever pause, ignore or dry run say: a missed label cannot be repaired.
func Retirement(a kube.Agent) RetireStep {
	switch {
	case a.Deleting:
		return RetireNothing
	case a.Bound && !a.WasClaimed():
		return RetireLabel
	case a.Bound || !a.WasClaimed():
		return RetireNothing
	}
	return RetireCandidate
}

// Retirement states; also the state label of herzi_retiring_agents. Blocked needs a person; paused and dry_run
// are chosen by one; waiting and removing resolve on their own.
const (
	RetireBlocked  = "blocked"
	RetirePaused   = "paused"
	RetireDryRun   = "dry_run"
	RetireWaiting  = "waiting"
	RetireRemoving = "removing"
)

// Wait reasons are stable and safe to log.
const (
	WaitNotRetiring = "not retiring"
	WaitHeld        = "held by an AgentMachine"
	WaitNoServer    = "no bmh label"
	WaitPoolUnknown = "pool unknown"
	WaitNodePools   = "nodepools unknown"
	WaitMachines    = "agentmachines unknown"
	WaitUnguarded   = "unguarded selector"
	WaitSelector    = "invalid selector"
	WaitNoWorkers   = "no workers"
	WaitPaused      = "pool paused"
	WaitDescribe    = "describe failed"
	WaitUninstall   = "uninstall running"
	WaitRunning     = "removal running"
	WaitBackoff     = "retry backoff"
	WaitCap         = "removal cap"
	WaitRecheck     = "recheck failed"
	WaitRejected    = "rejected by the API"
	WaitRejectedBad = "unreadable rejection time"
	WaitDryRun      = "dry run"
)

// RemoveRun is the latest execution of a server's remove id; the zero value means none exists.
type RemoveRun struct {
	Status  string
	Started time.Time
	Closed  time.Time
}

type RemoveInput struct {
	Agent         kube.Agent
	NodePools     []kube.NodePool // every NodePool on the hub
	NodePoolsErr  error
	Machines      []kube.AgentMachine // every AgentMachine and AgentMachineTemplate on the hub
	MachinesErr   error
	PoolErr       error // the Agent's InfraEnv could not be read
	Paused        bool
	Pollers       PollerStatus
	RejectedUntil time.Time // a rejected request is not repeated before this time
	RejectedErr   error
	Run           RemoveRun
	RunErr        error
	Uninstall     RemoveRun // the server's uninstall-server-from-hc run
	UninstallErr  error
	OpenRemovals  int
	OpenErr       error
	MaxOpen       int
	RetryAfter    time.Duration
	Now           time.Time
}

// RemoveDecision.Server is set only when the removal may be requested now.
type RemoveDecision struct {
	Server string
	State  string
	Reason string
	Object string // the NodePool, AgentMachine or template that could still claim the Agent
}

// DecideRemove fails closed: anything unknown waits.
func DecideRemove(in RemoveInput) RemoveDecision {
	a := in.Agent
	wait := func(state, reason string) RemoveDecision { return RemoveDecision{State: state, Reason: reason} }
	switch {
	case Retirement(a) != RetireCandidate:
		return wait("", WaitNotRetiring)
	case a.HeldByMachine():
		return wait(RetireBlocked, WaitHeld)
	case a.ServerName() == "":
		return wait(RetireBlocked, WaitNoServer)
	case in.PoolErr != nil:
		return wait(RetireBlocked, WaitPoolUnknown)
	case in.NodePoolsErr != nil:
		return wait(RetireBlocked, WaitNodePools)
	case in.MachinesErr != nil:
		return wait(RetireBlocked, WaitMachines)
	}
	if claimer, err := Unguarded(a, in.NodePools, in.Machines); claimer != "" {
		d := wait(RetireBlocked, WaitUnguarded)
		if err != nil {
			d.Reason = WaitSelector
		}
		d.Object = claimer
		return d
	}
	if in.Paused {
		return wait(RetirePaused, WaitPaused)
	}
	p := in.Pollers
	if p.Err != nil || p.Remove == 0 || p.Activity == 0 || p.Segment == 0 {
		return wait(RetireBlocked, WaitNoWorkers)
	}
	if in.RejectedErr != nil {
		return wait(RetireBlocked, WaitRejectedBad)
	}
	if in.Now.Before(in.RejectedUntil) {
		return wait(RetireBlocked, WaitRejected)
	}
	if in.RunErr != nil || in.UninstallErr != nil {
		return wait(RetireWaiting, WaitDescribe)
	}
	// An uninstall waits for this very Agent to become a clean free one; removing it first fails that run.
	if in.Uninstall.Status == StatusRunning {
		return wait(RetireWaiting, WaitUninstall)
	}
	switch in.Run.Status {
	case "", StatusNotFound:
	case StatusRunning:
		return wait(RetireRemoving, WaitRunning)
	default:
		if in.Now.Sub(in.Run.Closed) < in.RetryAfter {
			return wait(RetireWaiting, WaitBackoff)
		}
	}
	if in.OpenErr != nil {
		return wait(RetireWaiting, WaitDescribe)
	}
	if in.OpenRemovals >= in.MaxOpen {
		return wait(RetireWaiting, WaitCap)
	}
	return RemoveDecision{Server: a.ServerName(), State: RetireRemoving}
}

// Unguarded names the first selector that still matches the Agent: an Agent-platform NodePool, a template that new
// AgentMachines are cloned from, or an AgentMachine still looking for an Agent. CAPI picks with the AgentMachine's own
// copy of the selector, which HyperShift and the MachineSet can leave behind the NodePool.
func Unguarded(a kube.Agent, nodePools []kube.NodePool, machines []kube.AgentMachine) (string, error) {
	set := labels.Set(a.Labels)
	for _, np := range nodePools {
		if np.PlatformType != "Agent" {
			continue
		}
		ref := "NodePool " + np.Namespace + "/" + np.Name
		if matched, err := matches(np.Selector, set, ref); matched || err != nil {
			return ref, err
		}
	}
	for _, m := range machines {
		if m.HasAgent || m.Deleting {
			continue
		}
		if matched, err := matches(m.Selector, set, m.Ref()); matched || err != nil {
			return m.Ref(), err
		}
	}
	return "", nil
}

func matches(selector kube.Selector, set labels.Set, ref string) (bool, error) {
	s, err := selector.LabelSelector()
	if err != nil {
		return false, fmt.Errorf("%s selector: %w", ref, err)
	}
	return s.Matches(set), nil
}
