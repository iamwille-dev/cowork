package cowork

import (
	"math"
	"strconv"
	"time"
)

type modelInvocation struct {
	ModelID, Provider, Status string
	DurationMS                int64
	InputTokens, OutputTokens *int64
	CostUSD                   *float64
}

type workerTelemetry struct {
	Invocations []modelInvocation
}

func agentTrackingType(role string) string {
	switch role {
	case "Social Media":
		return "social_media"
	case "Developer":
		return "developer"
	case "Product Manager":
		return "product_manager"
	case "Sales Lead":
		return "sales_lead"
	default:
		return "other"
	}
}

func startTrackedRun(d *database, space *Workspace, request *workerRequest, agent workspaceAgent, run, trigger, channel string, started time.Time) {
	request.TelemetryRunID = run
	request.TelemetryStarted = &started
	request.TelemetryAgentID = agent.ID
	request.TelemetryChannel = channel
	workflow := "cowork_chat_v1"
	if trigger == "task" || trigger == "schedule" {
		workflow = "cowork_task_v1"
	}
	d.trackSystem("agent_run_started", run, space, agent.ID, request.ThreadID, channel, run, map[string]any{"run_id": run,
		"agent_type": agentTrackingType(agent.Role), "trigger_type": trigger, "workflow_version": workflow})
}

func trackedCost(cost *float64) (float64, bool) {
	returnValue := float64(0)
	if cost != nil && *cost >= 0 && !math.IsNaN(*cost) && !math.IsInf(*cost, 0) {
		return *cost, true
	}
	return returnValue, false
}

func finishTrackedRun(d *database, space *Workspace, request workerRequest, result workerResponse, status, code string) {
	run := request.TelemetryRunID
	if run == "" || request.TelemetryStarted == nil {
		return
	}
	duration := max(0, time.Since(*request.TelemetryStarted).Milliseconds())
	channel, agent := request.TelemetryChannel, request.TelemetryAgentID
	cost, totalKnown := float64(0), result.Telemetry != nil && len(result.Telemetry.Invocations) > 0
	stepCount := 0
	if telemetry := result.Telemetry; telemetry != nil {
		for i, invocation := range telemetry.Invocations {
			if i >= 200 {
				totalKnown = false
				break
			}
			stepID := hashToken(run + ":" + strconv.Itoa(i))
			stepCount++
			status := invocation.Status
			if status != "succeeded" && status != "failed" {
				status = "failed"
			}
			provider, model := invocation.Provider, invocation.ModelID
			if !trackingString.MatchString(provider) {
				provider = "unknown"
			}
			if !trackingString.MatchString(model) {
				model = "unknown"
			}
			ms := max(0, invocation.DurationMS)
			props := map[string]any{"run_id": run, "model_provider": provider, "model_id": model, "prompt_version": "cowork_v1", "duration_ms": ms, "status": status, "cost_status": "unavailable"}
			if invocation.InputTokens != nil && *invocation.InputTokens >= 0 {
				props["input_tokens"] = *invocation.InputTokens
			}
			if invocation.OutputTokens != nil && *invocation.OutputTokens >= 0 {
				props["output_tokens"] = *invocation.OutputTokens
			}
			if value, known := trackedCost(invocation.CostUSD); known {
				props["cost_usd"], props["cost_status"] = value, "reported"
				cost += value
			} else {
				totalKnown = false
			}
			d.trackSystem("model_invocation_completed", stepID, space, agent, request.ThreadID, channel, run, props)
			d.trackSystem("agent_step_completed", stepID, space, agent, request.ThreadID, channel, run, map[string]any{"run_id": run, "step_id": stepID, "step_type": "model", "status": status, "duration_ms": ms})
		}
	}
	if len(result.ApprovalRequests) > 0 {
		d.trackSystem("agent_run_waiting", run, space, agent, request.ThreadID, channel, run, map[string]any{"run_id": run, "wait_reason": "human_approval"})
		if status == "succeeded" {
			status = "partial"
		}
	}
	props := map[string]any{"run_id": run, "agent_type": agentTrackingType(request.Role), "status": status, "duration_ms": duration, "cost_status": "unavailable"}
	if result.Telemetry != nil {
		props["step_count"] = stepCount
	}
	if totalKnown && !math.IsInf(cost, 0) {
		props["cost_usd"], props["cost_status"] = cost, "reported"
	}
	if code != "" {
		props["error_code"] = code
	}
	d.trackSystem("agent_run_finished", run, space, agent, request.ThreadID, channel, run, props)
}
