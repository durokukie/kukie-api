package hosting

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"

	"github.com/durokukie/kukie-api/internal/jsontime"
)

// HostingStartRetry 는 시작하지 못한(start_failed) 배포 하나에 대해 서버가 한 일이다 (Kotlin 같은 이름).
// AI 가 시작 명령을 고르는 중(analyzing), 그 명령으로 다시 배포를 보냄(sent), 다시 배포하지 않음(skipped).
// Redis 에 Jackson 과 같은 JSON 으로 두어 두 서버가 서로의 값을 읽는다.
type HostingStartRetry struct {
	Status    string           `json:"status" doc:"analyzing, sent, skipped"`
	At        jsontime.Instant `json:"at"`
	Start     *string          `json:"start"`
	Reason    *string          `json:"reason" doc:"AI 가 그 명령을 고른 까닭이나 다시 배포하지 않은 까닭"`
	CommandID *string          `json:"commandId"`
}

const (
	retryAnalyzing = "analyzing"
	retrySent      = "sent"
	retrySkipped   = "skipped"
	// 고르다 서버가 멈췄으면 고르는 중으로 남는다. 오래됐으면 다시 배포하지 않은 것으로 본다
	retryAnalyzingLimit = 3 * time.Minute
	retryTTL            = 30 * 24 * time.Hour
	retriesPerDay       = 5
	retryLogBytes       = 12_000
	maxStart            = 500
	maxReason           = 1_000

	retryNoAnswer   = "AI 가 시간 안에 답하지 않았어요."
	retryNoReason   = "AI 가 시작 명령을 고르지 못했어요."
	retrySuperseded = "그사이 새 배포가 시작돼 다시 배포하지 않았어요."
	retryTooMany    = "오늘 자동 재시도를 다 써서 다시 배포하지 않았어요."

	phaseFailed    = "failed"
	phaseSucceeded = "succeeded"
	codeStart      = "start_failed"
)

func (r HostingStartRetry) settled(now time.Time) HostingStartRetry {
	if r.Status == retryAnalyzing && now.Sub(r.At.Time) > retryAnalyzingLimit {
		r.Status, r.Reason = retrySkipped, ptr(retryNoAnswer)
	}
	return r
}

func retryKey(app *HostingApp, d *HostingDeployment) string {
	return "hosting:start-retry:" + app.Team + ":" + app.App + ":" + app.Generation + ":" + d.DeploymentID
}

func (s *Service) nowSecond() jsontime.Instant {
	return jsontime.InstantAt(s.now().Truncate(time.Second))
}

// retryOf 는 배포에 대해 이미 한 일이다. 없으면 nil (Kotlin HostingStartRetries.of).
func (s *Service) retryOf(ctx context.Context, app *HostingApp, d *HostingDeployment) (*HostingStartRetry, error) {
	v, err := s.redis.Get(ctx, retryKey(app, d)).Result()
	if errors.Is(err, goredis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r HostingStartRetry
	if json.Unmarshal([]byte(v), &r) != nil {
		return nil, nil
	}
	r = r.settled(s.now())
	return &r, nil
}

func (s *Service) saveRetry(ctx context.Context, key string, r HostingStartRetry) error {
	raw, _ := json.Marshal(r)
	return s.redis.Set(ctx, key, raw, retryTTL).Err()
}

// followRetry 는 배포에 대해 한 일을 주고, 아직 아무것도 하지 않았고 재시도할 배포면 AI 에게 시작 명령을 고르게 한다(답을 기다리지 않는다).
// 서버는 배포를 따로 지켜보지 않아서, 화면이나 에이전트가 그 실패를 처음 읽을 때 시작한다 (Kotlin HostingStartRetries.follow).
func (s *Service) followRetry(ctx context.Context, userID uuid.UUID, app *HostingApp, d *HostingDeployment) (*HostingStartRetry, error) {
	if r, err := s.retryOf(ctx, app, d); err != nil || r != nil {
		return r, err
	}
	ok, err := s.retriable(ctx, app, d)
	if err != nil || !ok {
		return nil, err
	}
	analyzing := HostingStartRetry{Status: retryAnalyzing, At: s.nowSecond()}
	key := retryKey(app, d)
	raw, _ := json.Marshal(analyzing)
	claimed, err := s.redis.SetNX(ctx, key, raw, retryTTL).Result()
	if err != nil {
		return nil, err
	}
	if !claimed {
		return s.retryOf(ctx, app, d)
	}
	if ok, err := s.rate.TryAcquire(ctx, "start-retry:"+userID.String(), retriesPerDay, 24*time.Hour); err != nil {
		return nil, err
	} else if !ok {
		skipped := HostingStartRetry{Status: retrySkipped, At: s.nowSecond(), Reason: ptr(retryTooMany)}
		return &skipped, s.saveRetry(ctx, key, skipped)
	}
	appCopy, dCopy := *app, *d
	s.async(func() { s.retry(context.WithoutCancel(ctx), key, &appCopy, &dCopy) })
	return &analyzing, nil
}

// retriable: 빌드는 됐지만 시작하지 못한 자동 감지 빌드만. 사용자가 kukie.json 에 적은 start 나 Dockerfile 로 빌드한 앱, 재시도한 배포는 건드리지 않는다.
func (s *Service) retriable(ctx context.Context, app *HostingApp, d *HostingDeployment) (bool, error) {
	b := d.Build
	if b == nil || !s.analyzer.Enabled(ctx) || d.Phase != phaseFailed || d.Failure == nil || d.Failure.Code != codeStart ||
		b.Method != "auto" || d.Config.Start != nil || d.Retry != nil || app.Latest.DeploymentID != d.DeploymentID ||
		(app.Uploaded() && !uploadIDPattern.MatchString(d.Commit.SHA)) {
		return false, nil
	}
	sus, err := s.apps.Suspension(ctx, app)
	return sus == nil, err
}

type startChoice struct {
	start     *string
	confident bool
	reason    *string
}

func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }

func parseChoice(answer string) startChoice {
	node := jsonObject(answer)
	if node == nil {
		return startChoice{}
	}
	var c startChoice
	if s, ok := jsonString(node["start"]); ok {
		s = kotlinTrim(s)
		if s != "" && utf16Len(s) <= maxStart && !strings.ContainsAny(s, "\n\r\x00") {
			c.start = &s
		}
	}
	var b bool
	if raw := node["confident"]; raw != nil && json.Unmarshal(raw, &b) == nil {
		c.confident = b
	}
	if s, ok := jsonString(node["reason"]); ok {
		if s = kotlinTrim(s); s != "" {
			s = takeChars(s, maxReason)
			c.reason = &s
		}
	}
	return c
}

// retry 는 AI 가 고른 명령으로 다시 배포를 보낸다. 무엇을 했든 결과를 남긴다.
func (s *Service) retry(ctx context.Context, key string, app *HostingApp, d *HostingDeployment) {
	skipped := func(reason string) HostingStartRetry {
		return HostingStartRetry{Status: retrySkipped, At: s.nowSecond(), Reason: ptr(reason)}
	}
	result, err := func() (HostingStartRetry, error) {
		tail, err := s.apps.BuildLogTail(ctx, app, d.DeploymentID, retryLogBytes)
		if err != nil {
			return HostingStartRetry{}, err
		}
		answer, err := s.analyzer.Analyze(ctx, startCommandSystem, startCommandPrompt(d, deref(tail)), answerStart)
		if err != nil {
			return HostingStartRetry{}, err
		}
		c := parseChoice(answer)
		switch {
		case c.reason == nil:
			return skipped(retryNoReason), nil
		case c.start == nil || !c.confident:
			return skipped(*c.reason), nil
		case d.Build != nil && d.Build.Start != nil && *c.start == *d.Build.Start:
			return skipped(*c.reason), nil
		}
		// 그사이 새 배포가 시작됐으면 옛 커밋(업로드)으로 되돌리지 않는다
		latest, err := s.apps.AppOf(ctx, Identity{ID: app.Owner.ID, Login: app.Team}, app.App)
		if err != nil {
			return HostingStartRetry{}, err
		}
		if latest == nil || latest.Generation != app.Generation || latest.Latest.DeploymentID != d.DeploymentID {
			return skipped(retrySuperseded), nil
		}
		c2 := retryCommand(app, d, *c.start)
		sent := HostingStartRetry{Status: retrySent, At: s.nowSecond(), Start: c.start, Reason: c.reason, CommandID: ptr(c2.CommandID)}
		// 보낸 뒤 서버가 멈춰도 읽는 쪽이 그 명령의 배포를 따라가도록 먼저 남긴다
		if err := s.saveRetry(ctx, key, sent); err != nil {
			return HostingStartRetry{}, err
		}
		if err := s.queue.Send(ctx, c2); err != nil {
			return HostingStartRetry{}, err
		}
		s.logger.Info("시작 명령 재시도를 보냈습니다", "app", app.Team+"/"+app.App, "deployment", d.DeploymentID, "command", c2.CommandID)
		return sent, nil
	}()
	if err != nil {
		s.logger.Warn("시작 명령 재시도를 하지 못했습니다", "app", app.Team+"/"+app.App, "deployment", d.DeploymentID, "cause", err.Error())
		result = skipped(retryNoAnswer)
	}
	if err := s.saveRetry(ctx, key, result); err != nil {
		s.logger.Warn("시작 명령 재시도 결과를 남기지 못했습니다", "key", key, "error", err)
	}
}

// retryCommand 는 시작하지 못한 배포를 start 로 한 번 더 배포한다. 레포 앱은 재배포, 업로드 앱은 그 배포의 업로드(하루 보관)를 다시 보낸다.
func retryCommand(app *HostingApp, d *HostingDeployment, start string) HostingCommand {
	typ := cmdRedeploy
	if app.Uploaded() {
		typ = cmdUpload
	}
	c := commandOf(typ, app)
	c.Owner = HostingCommandAccount{ID: app.Owner.ID, Login: app.Owner.Login}
	if app.Uploaded() {
		c.Generation = nil
		c.Source = &HostingCommandSource{Key: uploadKey(app.Team, app.App, d.Commit.SHA), SHA: d.Commit.SHA}
	}
	c.Start, c.RetryOf = ptr(start), ptr(d.DeploymentID)
	return c
}

// HostingAppDetailResponse 는 Kotlin 같은 이름이다.
type HostingAppDetailResponse struct {
	App             HostingAppResponse           `json:"app"`
	Runtime         *HostingRuntimeResponse      `json:"runtime" doc:"앱이 지금 실행 중인지, 잠들었는지, 거듭 죽는지. 배포기가 아직 보지 않았으면 null"`
	Deployments     []HostingDeployment          `json:"deployments" doc:"최신순, 20건까지. 30일이 지난 배포는 없다"`
	AnalysisEnabled bool                         `json:"analysisEnabled" doc:"이 서버에서 실패 원인 AI 분석을 쓸 수 있는지"`
	StartRetries    map[string]HostingStartRetry `json:"startRetries" doc:"시작하지 못한 배포의 id 마다 서버가 한 일"`
}

// App 은 앱 상세다 (Kotlin GetHostingAppService). 마지막 배포가 시작하지 못했으면 여기서 재시도를 시작한다. 나머지는 이미 한 일만 읽는다.
func (s *Service) App(ctx context.Context, userID uuid.UUID, app string) (*HostingAppDetailResponse, error) {
	owned, err := s.apps.RequireOwned(ctx, userID, app)
	if err != nil {
		return nil, err
	}
	ds, err := s.apps.Deployments(ctx, owned)
	if err != nil {
		return nil, err
	}
	retries := map[string]HostingStartRetry{}
	for i := range ds {
		d := &ds[i]
		if d.Failure == nil || d.Failure.Code != codeStart {
			continue
		}
		var r *HostingStartRetry
		if i == 0 {
			r, err = s.followRetry(ctx, userID, owned, d)
		} else {
			r, err = s.retryOf(ctx, owned, d)
		}
		if err != nil {
			return nil, err
		}
		if r != nil {
			retries[d.DeploymentID] = *r
		}
	}
	sus, err := s.apps.Suspension(ctx, owned)
	if err != nil {
		return nil, err
	}
	rt, err := s.apps.Runtime(ctx, owned)
	if err != nil {
		return nil, err
	}
	return &HostingAppDetailResponse{App: appResponse(owned, sus), Runtime: runtimeResponse(rt), Deployments: ds,
		AnalysisEnabled: s.analyzer.Enabled(ctx), StartRetries: retries}, nil
}
