package cluster

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/durokukie/kukie-api/internal/apperr"
	"github.com/durokukie/kukie-api/internal/jsontime"
	"github.com/durokukie/kukie-api/internal/store"
)

// 모델 띄우기 오류 (Kotlin ClusterErrorCode)
var (
	ErrServedModelExists = apperr.New(http.StatusConflict, "SERVED_MODEL_EXISTS",
		"이미 올라간 모델이 있습니다. 클러스터에 모델 하나만 올릴 수 있으니 먼저 중지해 주세요.")
	ErrServedModelNotFound  = apperr.New(http.StatusNotFound, "SERVED_MODEL_NOT_FOUND", "그 모델을 찾을 수 없습니다.")
	ErrGPUAddonNotInstalled = apperr.New(http.StatusConflict, "GPU_ADDON_NOT_INSTALLED",
		"클러스터에 GPU 애드온이 없습니다. 애드온과 llm namespace 를 설치했는지 확인해 주세요.")
	ErrModelNotReady     = apperr.New(http.StatusConflict, "MODEL_NOT_READY", "모델이 실행 중이 아닙니다. GPU 화면에서 상태를 확인해 주세요.")
	ErrModelChatBusy     = apperr.New(http.StatusTooManyRequests, "MODEL_CHAT_BUSY", "진행 중인 대화가 있거나 모델이 요청을 더 받을 수 없습니다. 잠시 뒤 다시 시도해 주세요.")
	ErrModelChatRejected = apperr.New(http.StatusBadRequest, "MODEL_CHAT_REJECTED", "모델이 이 요청을 받지 않았습니다. 대화가 너무 길면 지우고 다시 시도해 주세요.")
	ErrModelChatTooLarge = apperr.New(http.StatusRequestEntityTooLarge, "MODEL_CHAT_TOO_LARGE", "대화가 너무 깁니다. 대화를 지우거나 줄여 주세요.")
	ErrModelChatTimeout  = apperr.New(http.StatusGatewayTimeout, "MODEL_CHAT_TIMEOUT", "응답 시간 상한이 지나 끊었습니다. 최대 토큰을 줄여 다시 시도해 주세요.")
)

// ServedModel CRD (오븐 오퍼레이터)
const (
	servingNamespace      = "llm"
	servedModelAPI        = "serving.kukie.io/v1alpha1"
	keepUntilAnnotation   = "serving.kukie.io/keep-until"
	measureAnnotation     = "serving.kukie.io/measure"
	phaseReady            = "Ready"
	phaseStopped          = "Stopped"
	servedModelWriteTries = 3
	measureRequestPrefix  = "m-"
	// 장당 값은 g6e.12xlarge 4장에서 gpt-oss-120b 를 띄운 실측 값을 나눈 것이다
	cpuRequestPerGPU      = 4
	memoryRequestGiPerGPU = 32
	memoryLimitGiPerGPU   = 64
)

// ServedModelResponse 는 Kotlin ServedModelResponse 다.
type ServedModelResponse struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Model     string `json:"model"`
}

// ExtendResponse 는 Kotlin ExtendServedModelResponse 다.
type ExtendResponse struct {
	KeepUntil string `json:"keepUntil"`
}

// MeasureResponse 는 Kotlin MeasureServedModelResponse 다.
type MeasureResponse struct {
	Request string `json:"request"`
}

// FavoriteRecorder 는 시작한 모델을 그 클러스터의 후보 즐겨찾기에 남긴다 (modelcatalog.Service.RememberStarted).
type FavoriteRecorder interface {
	RememberStarted(ctx context.Context, clusterID, userID uuid.UUID, model string)
}

// servedModelState 는 쿠버네티스 API 로 읽은 ServedModel 이다 (Kotlin ServedModelState).
type servedModelState struct {
	model, phase, resourceVersion *string
	deleting                      bool
	keepUntil, stopsAt            *time.Time
}

func servedModelsPath(namespace string) string {
	return "/apis/" + servedModelAPI + "/namespaces/" + namespace + "/servedmodels"
}

// servingAccess 는 모델 경로가 함께 쓰는 앞부분이다: 팀 관리자, EKS, 쿠버네티스 이름.
func (s *GPUService) servingAccess(ctx context.Context, clusterID, userID uuid.UUID, name string) (store.TblCluster, gpuAccess, error) {
	c, err := Writable(ctx, store.New(s.db), clusterID, userID)
	if err != nil {
		return c, gpuAccess{}, err
	}
	access, err := s.accessOf(ctx, c)
	if err != nil {
		return c, gpuAccess{}, err
	}
	// 이름이 쿠버네티스 API 주소에 그대로 들어간다
	if !ValidServedName(name) {
		return c, gpuAccess{}, ErrServedModelNotFound
	}
	return c, access, nil
}

// CreateServedModel 은 llm namespace 에 서버 설정의 엔진으로 ServedModel 을 만든다. 클러스터에 모델 하나만 둔다.
func (s *GPUService) CreateServedModel(ctx context.Context, clusterID, userID uuid.UUID, model string, storageGi, gpus int) (ServedModelResponse, error) {
	c, err := Writable(ctx, store.New(s.db), clusterID, userID)
	if err != nil {
		return ServedModelResponse{}, err
	}
	access, err := s.accessOf(ctx, c)
	if err != nil {
		return ServedModelResponse{}, err
	}
	name := ServedModelName(model)
	action := "start-model namespace=" + servingNamespace + " name=" + name + " model=" + model + " storageGi=" + strconv.Itoa(storageGi) +
		" gpus=" + strconv.Itoa(gpus)
	err = s.audit.Record(ctx, userID, clusterID, action, func() error {
		if !access.serving {
			return ErrGPUServingDenied
		}
		endpoint, err := endpointOf(c)
		if err != nil {
			return err
		}
		// 이름이 달라도 클러스터에 모델 하나다. 동시에 시작하면 둘 다 지나갈 수 있어 화면의 확인 창에 기댄다
		res, err := s.eks.Kube(ctx, access.cred, endpoint, http.MethodGet, servedModelsPath(servingNamespace)+"?limit=1", nil)
		if err != nil {
			return err
		}
		if err := s.eks.requireServingSuccess(ctx, res.Status, ErrGPUAddonNotInstalled); err != nil {
			return err
		}
		var list struct {
			Items *[]json.RawMessage `json:"items"`
		}
		if json.Unmarshal(res.Body, &list) != nil || list.Items == nil {
			return ErrGPUClusterAPIFailed
		}
		if len(*list.Items) > 0 {
			return ErrServedModelExists
		}
		body, err := json.Marshal(s.servedModelBody(name, model, storageGi, gpus))
		if err != nil {
			return err
		}
		res, err = s.eks.Kube(ctx, access.cred, endpoint, http.MethodPost, servedModelsPath(servingNamespace), body)
		if err != nil {
			return err
		}
		if res.Status == http.StatusConflict {
			return ErrServedModelExists
		}
		return s.eks.requireServingSuccess(ctx, res.Status, ErrGPUAddonNotInstalled)
	})
	if err != nil {
		return ServedModelResponse{}, err
	}
	// 시작한 모델은 그 클러스터의 후보 즐겨찾기에 남긴다 — 측정한 모델이 다운로드 순위에서 밀려도 후보에 남게
	if s.favorites != nil {
		s.favorites.RememberStarted(ctx, clusterID, userID, model)
	}
	return ServedModelResponse{Namespace: servingNamespace, Name: name, Model: model}, nil
}

func (s *GPUService) servedModelBody(name, model string, storageGi, gpus int) map[string]any {
	args := make([]any, 0, len(s.settings.EngineArgs))
	for _, a := range s.settings.EngineArgs {
		args = append(args, a)
	}
	engine := map[string]any{"image": s.settings.EngineImage, "args": args, "gpus": gpus}
	// 1장이면 넣지 않아 오븐 기본값을 쓴다
	if gpus >= 2 {
		engine["resources"] = map[string]any{
			"requests": map[string]any{"cpu": strconv.Itoa(cpuRequestPerGPU * gpus), "memory": strconv.Itoa(memoryRequestGiPerGPU*gpus) + "Gi"},
			"limits":   map[string]any{"memory": strconv.Itoa(memoryLimitGiPerGPU*gpus) + "Gi"},
		}
	}
	return map[string]any{
		"apiVersion": servedModelAPI,
		"kind":       "ServedModel",
		"metadata":   map[string]any{"name": name, "namespace": servingNamespace},
		"spec": map[string]any{
			"source":  map[string]any{"huggingface": model},
			"engine":  engine,
			"storage": map[string]any{"size": strconv.Itoa(storageGi) + "Gi", "retainOnDelete": true},
		},
	}
}

// DeleteServedModel 은 llm namespace 에서 ServedModel 을 지운다.
func (s *GPUService) DeleteServedModel(ctx context.Context, clusterID, userID uuid.UUID, name string) error {
	c, access, err := s.servingAccess(ctx, clusterID, userID, name)
	if err != nil {
		return err
	}
	return s.audit.Record(ctx, userID, clusterID, "stop-model namespace="+servingNamespace+" name="+name, func() error {
		if !access.serving {
			return ErrGPUServingDenied
		}
		endpoint, err := endpointOf(c)
		if err != nil {
			return err
		}
		res, err := s.eks.Kube(ctx, access.cred, endpoint, http.MethodDelete, servedModelsPath(servingNamespace)+"/"+name, nil)
		if err != nil {
			return err
		}
		return s.eks.requireServingSuccess(ctx, res.Status, ErrServedModelNotFound)
	})
}

// getServedModel 은 Kotlin getServedModel 이다. 404 는 SERVED_MODEL_NOT_FOUND.
func (s *GPUService) getServedModel(ctx context.Context, cred eksCredential, endpoint EKSEndpoint, name string) (servedModelState, error) {
	res, err := s.eks.Kube(ctx, cred, endpoint, http.MethodGet, servedModelsPath(servingNamespace)+"/"+name, nil)
	if err != nil {
		return servedModelState{}, err
	}
	if err := s.eks.requireServingSuccess(ctx, res.Status, ErrServedModelNotFound); err != nil {
		return servedModelState{}, err
	}
	var root map[string]any
	if json.Unmarshal(res.Body, &root) != nil {
		return servedModelState{}, ErrGPUClusterAPIFailed
	}
	metadata := object(root["metadata"])
	status := object(root["status"])
	return servedModelState{
		model:           text(object(object(root["spec"])["source"])["huggingface"]),
		phase:           text(status["phase"]),
		deleting:        text(metadata["deletionTimestamp"]) != nil,
		resourceVersion: text(metadata["resourceVersion"]),
		keepUntil:       instantOf(text(object(metadata["annotations"])[keepUntilAnnotation])),
		stopsAt:         instantOf(text(status["stopsAt"])),
	}, nil
}

// writeAnnotation 은 annotation 하나만 merge patch 로 쓴다. resourceVersion 이 그사이 바뀌었으면 쓰지 않고 false.
func (s *GPUService) writeAnnotation(ctx context.Context, cred eksCredential, endpoint EKSEndpoint, name, annotation, value, resourceVersion string) (bool, error) {
	body, err := json.Marshal(map[string]any{"metadata": map[string]any{"resourceVersion": resourceVersion, "annotations": map[string]any{annotation: value}}})
	if err != nil {
		return false, err
	}
	res, err := s.eks.kube(ctx, cred, endpoint, http.MethodPatch, servedModelsPath(servingNamespace)+"/"+name, body, "application/merge-patch+json")
	if err != nil {
		return false, err
	}
	if res.Status == http.StatusConflict {
		return false, nil
	}
	if err := s.eks.requireServingSuccess(ctx, res.Status, ErrServedModelNotFound); err != nil {
		return false, err
	}
	return true, nil
}

// ExtendServedModel 은 자동 중지를 지금부터 hours 뒤로 미룬다. 이미 더 늦게 멈출 예정이면 그 시각을 줄이지 않는다.
// 오븐의 상태 기록과 겹치면 충돌이 나서 다시 읽고 쓴다. 그래도 계속 겹치면 쿠버네티스 쪽 문제로 본다.
func (s *GPUService) ExtendServedModel(ctx context.Context, clusterID, userID uuid.UUID, name string, hours int) (ExtendResponse, error) {
	c, access, err := s.servingAccess(ctx, clusterID, userID, name)
	if err != nil {
		return ExtendResponse{}, err
	}
	var out ExtendResponse
	action := "extend-model namespace=" + servingNamespace + " name=" + name + " hours=" + strconv.Itoa(hours)
	err = s.audit.Record(ctx, userID, clusterID, action, func() error {
		if !access.serving {
			return ErrGPUServingDenied
		}
		endpoint, err := endpointOf(c)
		if err != nil {
			return err
		}
		for range servedModelWriteTries {
			state, err := s.getServedModel(ctx, access.cred, endpoint, name)
			if err != nil {
				return err
			}
			// 멈춘 모델은 오븐이 annotation 을 보지 않아 다시 뜨지 않는다
			if deref(state.phase) == phaseStopped || state.deleting {
				return ErrModelNotReady
			}
			if state.resourceVersion == nil {
				return ErrGPUClusterAPIFailed
			}
			keepUntil := s.now().Add(time.Duration(hours) * time.Hour).Truncate(time.Second)
			for _, t := range []*time.Time{state.keepUntil, state.stopsAt} {
				if t != nil && t.After(keepUntil) {
					keepUntil = *t
				}
			}
			value := jsontime.InstantAt(keepUntil).String()
			written, err := s.writeAnnotation(ctx, access.cred, endpoint, name, keepUntilAnnotation, value, *state.resourceVersion)
			if err != nil {
				return err
			}
			if written {
				out = ExtendResponse{KeepUntil: value}
				return nil
			}
		}
		return ErrGPUClusterAPIFailed
	})
	return out, err
}

// MeasureServedModel 은 오븐에 측정을 요청한다 (annotation 값이 바뀌면 새 측정). 측정은 GPU 를 가득 채우므로 Ready 인 모델에만 건다.
func (s *GPUService) MeasureServedModel(ctx context.Context, clusterID, userID uuid.UUID, name string) (MeasureResponse, error) {
	c, access, err := s.servingAccess(ctx, clusterID, userID, name)
	if err != nil {
		return MeasureResponse{}, err
	}
	var out MeasureResponse
	err = s.audit.Record(ctx, userID, clusterID, "measure-model namespace="+servingNamespace+" name="+name, func() error {
		if !access.serving {
			return ErrGPUServingDenied
		}
		endpoint, err := endpointOf(c)
		if err != nil {
			return err
		}
		for range servedModelWriteTries {
			state, err := s.getServedModel(ctx, access.cred, endpoint, name)
			if err != nil {
				return err
			}
			// 이미 측정 중이면 Measuring 이라 여기서 걸러진다
			if deref(state.phase) != phaseReady || state.deleting {
				return ErrModelNotReady
			}
			if state.resourceVersion == nil {
				return ErrGPUClusterAPIFailed
			}
			request := measureRequestPrefix + strconv.FormatInt(s.now().Unix(), 10)
			written, err := s.writeAnnotation(ctx, access.cred, endpoint, name, measureAnnotation, request, *state.resourceVersion)
			if err != nil {
				return err
			}
			if written {
				out = MeasureResponse{Request: request}
				return nil
			}
		}
		return ErrGPUClusterAPIFailed
	})
	return out, err
}

func object(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// text 는 Kotlin textOrNull 이다: 글자일 때만.
func text(v any) *string {
	s, ok := v.(string)
	if !ok {
		return nil
	}
	return &s
}

// instantOf 는 오븐과 같이 RFC3339 만 읽고, 읽지 못하는 값은 없는 것으로 본다.
func instantOf(s *string) *time.Time {
	if s == nil {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, *s)
	if err != nil {
		return nil
	}
	return &t
}
