package gitops

import (
	"context"
	"net/http"
	"strconv"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/auth"
	"github.com/durokukie/kukie-api/internal/httpapi"
	"github.com/durokukie/kukie-api/internal/team"
)

// Handler 는 /teams/{teamId}/github-app 과 GitHub 이 부르는 /github-app/setup 이다.
type Handler struct {
	svc   *Service
	authn *auth.Authenticator
	guard *team.Guard
}

// NewHandler 를 만든다.
func NewHandler(svc *Service, authn *auth.Authenticator, guard *team.Guard) *Handler {
	return &Handler{svc: svc, authn: authn, guard: guard}
}

// TeamPath 는 {teamId} 경로다.
type TeamPath struct {
	TeamID string `path:"teamId" format:"uuid"`
}

type setupInput struct {
	InstallationID string `query:"installation_id"`
	SetupAction    string `query:"setup_action"`
	State          string `query:"state"`
	Code           string `query:"code" doc:"설치 때 사용자 인증(OAuth)을 켰으면 GitHub 이 붙인다"`
}

type (
	linkOutput   struct{ Body InstallLink }
	statusOutput struct{ Body StatusResponse }
	setupOutput  struct {
		Status   int
		Location string `header:"Location"`
	}
)

// Register 는 경로를 올린다.
func (h *Handler) Register(api huma.API) {
	member := huma.Middlewares{h.authn.Required(api), h.guard.Require(api, team.RoleMember)}
	admin := huma.Middlewares{h.authn.Required(api), h.guard.Require(api, team.RoleAdmin)}
	op := func(id, method, path, summary string, mw huma.Middlewares) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Tags: []string{"gitops"},
			Security: httpapi.Authenticated, Middlewares: mw}
	}
	const base = "/teams/{teamId}/github-app"
	huma.Register(api, op("start-github-install", http.MethodPost, base+"/installations", "GitHub App 설치 링크 (팀 관리자)", admin), h.start)
	huma.Register(api, op("get-github-app-status", http.MethodGet, base, "팀의 GitHub App 설치 상태", member), h.status)
	huma.Register(api, op("refresh-github-app", http.MethodPost, base+"/refresh", "묶인 설치를 GitHub 에서 다시 읽기 (팀 관리자)", admin), h.refresh)
	huma.Register(api, huma.Operation{
		OperationID: "github-app-setup", Method: http.MethodGet, Path: "/github-app/setup", Tags: []string{"gitops"},
		Summary:       "GitHub App Setup URL. 설치 뒤 GitHub 이 브라우저를 보낸다. 늘 웹 앱(/github-app/setup?result=…)으로 302",
		DefaultStatus: http.StatusFound,
	}, h.setup)
}

func teamAndUser(ctx context.Context, teamID string) (uuid.UUID, uuid.UUID, error) {
	sub, ok := auth.UserFrom(ctx)
	if !ok {
		return uuid.Nil, uuid.Nil, auth.ErrUnauthorized
	}
	id, err := uuid.Parse(teamID)
	if err != nil {
		return uuid.Nil, uuid.Nil, apperr.BadRequest
	}
	return id, sub.UserID, nil
}

func (h *Handler) start(ctx context.Context, in *TeamPath) (*linkOutput, error) {
	teamID, userID, err := teamAndUser(ctx, in.TeamID)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.StartInstall(ctx, teamID, userID)
	return &linkOutput{Body: out}, err
}

func (h *Handler) status(ctx context.Context, in *TeamPath) (*statusOutput, error) {
	teamID, _, err := teamAndUser(ctx, in.TeamID)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.Status(ctx, teamID)
	return &statusOutput{Body: out}, err
}

func (h *Handler) refresh(ctx context.Context, in *TeamPath) (*statusOutput, error) {
	teamID, _, err := teamAndUser(ctx, in.TeamID)
	if err != nil {
		return nil, err
	}
	out, err := h.svc.Refresh(ctx, teamID)
	return &statusOutput{Body: out}, err
}

func (h *Handler) setup(ctx context.Context, in *setupInput) (*setupOutput, error) {
	input := SetupInput{SetupAction: in.SetupAction, Code: in.Code}
	// 숫자가 아니면 없는 것으로 본다 (Kotlin toLongOrNull)
	if id, err := strconv.ParseInt(in.InstallationID, 10, 64); err == nil {
		input.InstallationID = &id
	}
	if in.State != "" {
		input.State = &in.State
	}
	location, err := h.svc.Setup(ctx, input)
	if err != nil {
		return nil, err
	}
	return &setupOutput{Status: http.StatusFound, Location: location}, nil
}
