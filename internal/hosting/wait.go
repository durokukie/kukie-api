package hosting

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
)

// HostingAgentDeployStatusResponse 는 Kotlin 같은 이름이다 (@JsonInclude(NON_NULL)).
type HostingAgentDeployStatusResponse struct {
	Done    bool            `json:"done"`
	Status  string          `json:"status" doc:"queued, building, deploying, retrying, succeeded, failed"`
	Elapsed int64           `json:"elapsed"`
	URL     *string         `json:"url,omitempty"`
	Build   *HostingBuild   `json:"build,omitempty"`
	Failure *HostingFailure `json:"failure,omitempty" doc:"failure.code 는 배포기의 실패 코드와 거절 이유, 그리고 stuck(오래 움직이지 않음)"`
	Hint    *string         `json:"hint,omitempty" doc:"사용자에게 그대로 전해도 되는 한국어 안내"`
	LogTail *string         `json:"logTail,omitempty" doc:"빌드 로그 끝 8000자"`
	Next    *string         `json:"next,omitempty" doc:"성공한 업로드 앱에만: 레포 연결 안내 한 줄"`
}

const (
	statusQueued   = "queued"
	statusRetrying = "retrying"
	codeStuck      = "stuck"
	codeInterrupt  = "interrupted"
	codeAppDeleted = "app_deleted"
	waitLogBytes   = 8192
	waitsPerMinute = 30
	checkInterval  = 3 * time.Second
	searchInterval = 30 * time.Second
	// 한 단계는 길어야 17분(빌드 Job 16분과 로그 읽기)이다
	stalled = 25 * time.Minute
	// 끊긴 명령은 새 배포기가 큐 앞의 다른 명령(빌드 16분까지) 뒤에 다시 한다
	redoWait = 20 * time.Minute
	// 배포기는 2시간 넘은 업로드 명령을 거절한다. 그보다 길게 둔다
	queuedLimit = 130 * time.Minute
	noLogHint   = "배포가 실패했지만 로그를 받지 못했습니다. failure.message 에 원인이 있으면 그대로 고치고, 없으면 코드를 고치지 말고 같은 소스로 새 배포를 한 번만 만드세요. 또 실패하면 멈추고 사용자에게 Kukie 에 문의하라고 전하세요."
)

var logHints = map[string]bool{"build_failed": true, "build_timeout": true, "start_failed": true}

// hints 는 에이전트가 사용자에게 그대로 전해도 되는 안내다 (Kotlin WaitHostingAgentDeployService.HINTS).
var hints = map[string]string{
	"config_invalid":    "kukie.json 이 형식에 맞지 않습니다. failure.message 대로 고친 뒤 새 배포를 만드세요.",
	"not_detected":      "어떤 앱인지 알아내지 못했습니다. Dockerfile 을 추가한 뒤 새 배포를 만드세요.",
	"no_dockerfile":     "어떤 앱인지 알아내지 못했습니다. Dockerfile 을 추가한 뒤 새 배포를 만드세요.",
	"no_start":          "시작 명령을 찾지 못했습니다. kukie.json 에 start 를 적거나 start 스크립트를 만든 뒤 새 배포를 만드세요.",
	"start_mismatch":    "시작 명령이 가리키는 Python 모듈이 프로젝트에 없습니다. failure.message 에 kukie.json 예시가 있으면 그대로 루트의 kukie.json 에 넣고, 없으면 앱 객체가 있는 파일로 start 를 적은 뒤 새 배포를 만드세요.",
	"wrong_root":        "올린 폴더 맨 위에 앱이 없습니다. failure.message 에 적힌 하위 폴더 안에서 다시 묶어 새 배포를 만드세요.",
	"build_failed":      "빌드가 실패했습니다. logTail 의 오류를 보고 코드를 고친 뒤 새 배포를 만드세요.",
	"build_lost":        "Kukie 빌드 서버가 빌드를 시작하기 전에 멈췄습니다. 자동으로 한 번 다시 했는데도 그랬습니다. 코드를 고치지 말고, 몇 분 뒤 같은 소스로 새 배포를 한 번만 만드세요. 또 그러면 멈추고 사용자에게 Kukie 에 문의하라고 전하세요.",
	"build_timeout":     "빌드가 15분을 넘었습니다. 빌드를 가볍게 하거나 Dockerfile 을 만든 뒤 새 배포를 만드세요.",
	"start_failed":      "앱이 뜨지 않았습니다. logTail 의 === app === 아래 출력을 보고, 앱이 PORT 환경변수의 포트에서 받는지와 빠진 의존성이 없는지 확인하세요. 시작 명령이 틀렸으면 맞는 명령을 루트의 kukie.json 에 {\"start\": \"...\"} 로 적은 뒤 새 배포를 만드세요.",
	"app_limit":         "앱이 이미 3개입니다. 앱을 지우거나 있는 앱 이름으로 배포하세요.",
	"not_allowed":       "아직 호스팅을 쓸 수 없는 계정입니다. 사용자에게 Kukie 의 앱 배포 화면에서 사용 신청을 먼저 하라고 전하세요.",
	"invalid_team_name": "이 GitHub 계정 이름으로는 앱을 만들 수 없습니다.",
	"invalid_app_name":  "앱 이름이 규칙에 맞지 않습니다. 이름을 바꿔 새 배포를 만드세요.",
	"name_too_long":     "계정 이름과 앱 이름을 합친 길이가 깁니다. 더 짧은 앱 이름으로 새 배포를 만드세요.",
	"suspended":         "이 앱은 정지돼 있어 배포할 수 없습니다. 다시 시도하지 말고, 사용자에게 Kukie 에 문의하라고 전하세요.",
	"source_mismatch":   "이 이름의 앱은 레포에 연결돼 있습니다. 그 레포에 push 하면 배포됩니다.",
	"app_name_taken":    "이 이름의 앱은 다른 GitHub 계정이 올린 앱입니다. 다른 앱 이름으로 새 배포를 만드세요.",
	"account_renamed":   "GitHub 계정 이름을 바꾸기 전 이름의 팀이 남아 있어 배포할 수 없습니다. 다시 시도하지 말고, 사용자에게 Kukie 에 문의해 예전 팀을 지운 뒤 배포하라고 전하세요.",
	codeAppDeleted:      "배포하는 동안 앱이 지워졌습니다. 다시 배포하려면 새 배포를 만드세요.",
	"internal":          "Kukie 쪽 문제입니다. 한 번만 새 배포를 만들어 다시 해 보고, 또 실패하면 멈추세요.",
	"deploy_failed":     "Kukie 쪽 문제입니다. 한 번만 새 배포를 만들어 다시 해 보고, 또 실패하면 멈추세요.",
	codeInterrupt:       "Kukie 배포기가 다시 시작되는 동안 이 배포가 끊겼습니다. 한 번만 새 배포를 만들어 다시 해 보고, 또 그러면 멈추세요.",
	codeStuck:           "배포가 오래 진행되지 않습니다. 한 번만 새 배포를 만들어 다시 해 보고, 또 그러면 멈추세요.",
}

// WaitDeploy 는 배포가 끝나거나 timeout(최대 AgentDeployWait)이 지날 때까지 기다려 상태를 준다 (Kotlin WaitHostingAgentDeployService).
// 에이전트는 done 이 true 가 될 때까지 다시 부른다.
func (s *Service) WaitDeploy(ctx context.Context, userID uuid.UUID, id string, timeoutSeconds *int64) (*HostingAgentDeployStatusResponse, error) {
	ok, err := s.rate.TryAcquire(ctx, "wait:"+userID.String(), waitsPerMinute, time.Minute)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrTooManyRequests
	}
	wait := s.settings.AgentDeployWait
	if timeoutSeconds != nil {
		sec := min(max(*timeoutSeconds, 0), int64(s.settings.AgentDeployWait/time.Second))
		wait = time.Duration(sec) * time.Second
	}
	deadline := s.now().Add(wait)
	return hold(s.polls, func() (*HostingAgentDeployStatusResponse, error) {
		for {
			d, err := s.requireDeploy(ctx, userID, id)
			if err != nil {
				return nil, err
			}
			if d.CommandID == nil {
				return nil, ErrDeployNotStarted
			}
			st, err := s.deployStatus(ctx, d)
			if err != nil {
				return nil, err
			}
			if st.Done {
				if err := s.clearActive(ctx, d.Team, d.ID); err != nil {
					return nil, err
				}
			}
			if st.Done || deadline.Sub(s.now()) < checkInterval {
				return st, nil
			}
			if err := sleep(ctx, s.checkInterval); err != nil {
				return nil, err
			}
		}
	})
}

// settleActive 는 계정의 진행 중 표시가 가리키는 배포가 끝났으면 표시를 치운다. 아직 시작 중인 배포(commandId 없음)는 건드리지 않는다.
func (s *Service) settleActive(ctx context.Context, userID uuid.UUID, team string) error {
	id, err := s.activeOf(ctx, userID, team)
	if err != nil || id == "" {
		return err
	}
	d, err := s.findDeploy(ctx, id)
	if err != nil || d == nil || d.CommandID == nil {
		return err
	}
	st, err := s.deployStatus(ctx, d)
	if err != nil {
		return err
	}
	if st.Done {
		return s.clearActive(ctx, team, id)
	}
	return nil
}

func (s *Service) failed(elapsed int64, f HostingFailure, log, flow *string) *HostingAgentDeployStatusResponse {
	var parts []string
	if flow != nil {
		parts = append(parts, *flow)
	}
	parts = append(parts, hintFor(f.Code, log))
	return &HostingAgentDeployStatusResponse{Done: true, Status: phaseFailed, Elapsed: elapsed, Failure: &f, Hint: ptr(strings.Join(parts, " ")), LogTail: log}
}

// hintFor: 로그를 받지 못한 실패에는 없는 logTail 을 가리키지 않는다.
func hintFor(code string, log *string) string {
	if (log == nil || strings.TrimSpace(*log) == "") && logHints[code] {
		return noLogHint
	}
	if h, ok := hints[code]; ok {
		return h
	}
	return hints["internal"]
}

// deployStatus 는 Kotlin status 다. 앱 파일의 latest.commandId 가 이 명령인 동안은 그 배포를 따라간다. latest 가 다른 배포로 바뀐 뒤에는
// 마지막으로 본 배포의 기록을 읽는다. 배포기가 거절했으면 _skipped 의 commandId 가 이 명령이다.
func (s *Service) deployStatus(ctx context.Context, start *AgentDeploy) (*HostingAgentDeployStatusResponse, error) {
	d := *start
	account := Identity{ID: d.OwnerID, Login: d.Login}
	since := d.CreatedAt
	if d.StartedAt != nil {
		since = *d.StartedAt
	}
	elapsed := int64(s.now().Sub(since) / time.Second)
	app, err := s.apps.AppOf(ctx, account, d.App)
	if err != nil {
		return nil, err
	}
	if app != nil && eqPtr(app.Latest.CommandID, d.CommandID) && !eqPtr(&app.Latest.DeploymentID, d.DeploymentID) {
		d.DeploymentID, d.Generation = ptr(app.Latest.DeploymentID), ptr(app.Generation)
		if err := s.saveDeploy(ctx, &d); err != nil {
			return nil, err
		}
	}
	// 다른 배포가 latest 를 덮었으면 배포 기록에서 이 명령의 배포를 찾는다. 목록 읽기는 배포마다 30초에 한 번으로 줄인다
	if app != nil && d.DeploymentID == nil && !eqPtr(app.Latest.CommandID, d.CommandID) && d.StartedAt != nil && app.Latest.At.After(*d.StartedAt) {
		ok, err := s.rate.TryAcquire(ctx, "search:"+d.ID, 1, searchInterval)
		if err != nil {
			return nil, err
		}
		if ok {
			ds, err := s.apps.Deployments(ctx, app)
			if err != nil {
				return nil, err
			}
			for _, x := range ds {
				if eqPtr(x.CommandID, d.CommandID) {
					d.DeploymentID, d.Generation = ptr(x.DeploymentID), ptr(app.Generation)
					if err := s.saveDeploy(ctx, &d); err != nil {
						return nil, err
					}
					break
				}
			}
		}
	}
	if d.DeploymentID != nil {
		if app == nil || !eqPtr(&app.Generation, d.Generation) {
			return s.failed(elapsed, HostingFailure{Code: codeAppDeleted, Message: "the app was deleted during the deployment"}, nil, nil), nil
		}
		return s.deploymentStatus(ctx, &d, app, *d.DeploymentID, elapsed)
	}
	skipped, err := s.apps.LastSkipped(ctx, account)
	if err != nil {
		return nil, err
	}
	if skipped != nil && eqPtr(skipped.CommandID, d.CommandID) {
		return s.failed(elapsed, HostingFailure{Code: skipped.Reason, Message: "the deployer refused the upload"}, nil, nil), nil
	}
	if elapsed > int64(queuedLimit/time.Second) {
		return s.failed(elapsed, HostingFailure{Code: codeStuck, Message: "the deployer has not taken the upload"}, nil, nil), nil
	}
	return &HostingAgentDeployStatusResponse{Status: statusQueued, Elapsed: elapsed}, nil
}

func eqPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (s *Service) deploymentStatus(ctx context.Context, d *AgentDeploy, app *HostingApp, deploymentID string, elapsed int64) (*HostingAgentDeployStatusResponse, error) {
	record, err := s.apps.Deployment(ctx, app, deploymentID)
	if err != nil {
		return nil, err
	}
	phase := statusQueued
	updatedAt := app.Latest.At.Time
	switch {
	case record != nil:
		phase, updatedAt = record.Phase, record.UpdatedAt.Time
	case app.Latest.DeploymentID == deploymentID:
		phase = app.Latest.Phase
	}
	now := s.now()
	switch {
	case phase == phaseSucceeded:
		out := &HostingAgentDeployStatusResponse{Done: true, Status: phaseSucceeded, Elapsed: elapsed, URL: ptr(app.URL)}
		if record != nil {
			out.Build = record.Build
			out.Hint = record.Build.CorrectionNotice()
			if out.Hint == nil {
				if out.Hint, err = s.retryNotice(ctx, app, record); err != nil {
					return nil, err
				}
			}
		}
		if app.Uploaded() {
			out.Next = ptr("GitHub 레포를 연결하면 기본 브랜치에 push 할 때마다 자동으로 배포돼요: " + s.settings.WebAppURL + "/?go=hosting")
		}
		return out, nil
	case phase == phaseFailed && record != nil && record.Failure != nil && record.Failure.Code == codeInterrupt:
		// 배포기가 재시작돼 끊겼다. 명령은 큐로 돌아가 같은 명령의 새 배포가 생기고, status 가 그 배포로 옮겨 탄다
		if now.Sub(updatedAt) > redoWait {
			return s.failed(elapsed, HostingFailure{Code: codeInterrupt, Message: "the deployer restarted during this deployment"}, nil, nil), nil
		}
		return &HostingAgentDeployStatusResponse{Status: statusQueued, Elapsed: elapsed}, nil
	case phase == phaseFailed:
		var retry *HostingStartRetry
		if record != nil {
			if retry, err = s.followRetry(ctx, d.UserID, app, record); err != nil {
				return nil, err
			}
		}
		switch {
		case retry != nil && retry.Status == retryAnalyzing:
			// 에이전트는 계속 기다린다. 보낸 재시도는 그 명령의 배포를 따라간다
			return &HostingAgentDeployStatusResponse{Status: statusRetrying, Elapsed: elapsed}, nil
		case retry != nil && retry.Status == retrySent:
			// 배포기가 그 명령을 받거나 거절한 것을 본 뒤에야 옮겨 탄다
			skipped, err := s.apps.LastSkipped(ctx, Identity{ID: d.OwnerID, Login: d.Login})
			if err != nil {
				return nil, err
			}
			if eqPtr(app.Latest.CommandID, retry.CommandID) || app.Latest.At.After(retry.At.Time) || (skipped != nil && eqPtr(skipped.CommandID, retry.CommandID)) {
				switched := *d
				at := retry.At.Time
				switched.CommandID, switched.DeploymentID, switched.Generation, switched.StartedAt = retry.CommandID, nil, nil, &at
				if err := s.saveDeploy(ctx, &switched); err != nil {
					return nil, err
				}
				return s.deployStatus(ctx, &switched)
			}
			if now.Sub(retry.At.Time) > queuedLimit {
				return s.failed(elapsed, HostingFailure{Code: codeStuck, Message: "the deployer has not taken the retry"}, nil, nil), nil
			}
			return &HostingAgentDeployStatusResponse{Status: statusRetrying, Elapsed: elapsed}, nil
		}
		f := HostingFailure{Code: "internal", Message: "the deployment failed"}
		var log, flow *string
		if record != nil {
			if record.Failure != nil {
				f = *record.Failure
			}
			if record.HasLog {
				if log, err = s.apps.BuildLogTail(ctx, app, deploymentID, waitLogBytes); err != nil {
					return nil, err
				}
			}
			if flow, err = s.flowNotice(ctx, app, record, retry); err != nil {
				return nil, err
			}
		}
		return s.failed(elapsed, f, log, flow), nil
	}
	// 배포기는 한 번에 하나씩 하므로, 이 앱의 다른 명령이 이 배포의 마지막 기록 뒤에 기록됐으면 이 배포는 끊긴 것이다
	if app.Latest.DeploymentID != deploymentID && !eqPtr(app.Latest.CommandID, d.CommandID) && app.Latest.At.After(updatedAt) {
		return s.failed(elapsed, HostingFailure{Code: codeInterrupt, Message: "a later deployment of this app took its place"}, nil, nil), nil
	}
	if now.Sub(updatedAt) > stalled {
		return s.failed(elapsed, HostingFailure{Code: codeStuck, Message: "the deployment has not moved"}, nil, nil), nil
	}
	return &HostingAgentDeployStatusResponse{Status: phase, Elapsed: elapsed}, nil
}

// retryNotice 는 재시도로 뜬 배포의 안내다: 처음 명령과 AI 가 고른 명령, 다음에도 쓰려면 kukie.json 에 넣으라는 말.
func (s *Service) retryNotice(ctx context.Context, app *HostingApp, record *HostingDeployment) (*string, error) {
	if record.Retry == nil || record.Build == nil || record.Build.Retried == nil || !*record.Build.Retried {
		return nil, nil
	}
	first, err := s.apps.Deployment(ctx, app, record.Retry.Of)
	if err != nil {
		return nil, err
	}
	var start *string
	if first != nil && first.Build != nil {
		start = first.Build.Start
	}
	return ptr(startFlowSucceeded(start, record.Retry.Start)), nil
}

// flowNotice 는 시작하지 못한 배포에서 서버가 해 본 것(규칙 보정, AI 재시도와 그 결과)이다. 없으면 nil.
func (s *Service) flowNotice(ctx context.Context, app *HostingApp, record *HostingDeployment, retry *HostingStartRetry) (*string, error) {
	if record.Failure == nil || record.Failure.Code != codeStart {
		return nil, nil
	}
	var first *HostingDeployment
	if record.Retry != nil {
		var err error
		if first, err = s.apps.Deployment(ctx, app, record.Retry.Of); err != nil {
			return nil, err
		}
	}
	if first == nil {
		return startFlowFailed(record, nil, retry), nil
	}
	return startFlowFailed(first, record, retry), nil
}

// startFlowSucceeded·startFlowFailed 는 Kotlin HostingStartFlow 다.
func startFlowSucceeded(first *string, start string) string {
	head := "처음 시작 명령으로는 앱이 뜨지 않아, "
	if first != nil {
		head = "처음 시작 명령 '" + *first + "' 로는 앱이 뜨지 않아, "
	}
	return head + "AI 가 고른 '" + start + "' 로 한 번 더 배포해 떴어요. 다음 배포에도 이 명령을 쓰려면 루트의 kukie.json 에 " + kukieJSON(start) + " 를 넣으세요."
}

func startFlowFailed(first, again *HostingDeployment, retry *HostingStartRetry) *string {
	var steps []string
	b := first.Build
	switch {
	case first.Config.Start != nil:
		steps = append(steps, "kukie.json 의 시작 명령 '"+*first.Config.Start+"' 로 시작하지 못했어요.")
	case b != nil && b.Corrected != nil:
		steps = append(steps, "알아낸 시작 명령 '"+*b.Corrected+"' 를 규칙으로 '"+nullable(b.Start)+"' 로 고쳐 배포했지만 시작하지 못했어요.")
	case b != nil && b.Start != nil:
		steps = append(steps, "알아낸 시작 명령 '"+*b.Start+"' 로 시작하지 못했어요.")
	}
	switch {
	case again != nil:
		var start *string
		if again.Retry != nil {
			start = &again.Retry.Start
		}
		steps = append(steps, "AI 가 고른 '"+nullable(start)+"' 로 한 번 더 배포했지만 그것도 시작하지 못했어요.")
	case retry != nil && retry.Status == retrySkipped && retry.Reason != nil:
		steps = append(steps, "다시 배포하지 않은 까닭: "+*retry.Reason)
	}
	if len(steps) == 0 {
		return nil
	}
	return ptr(strings.Join(steps, " "))
}
