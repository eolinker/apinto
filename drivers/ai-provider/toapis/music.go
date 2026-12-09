package toapis

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	ai_convert "github.com/eolinker/apinto/ai-convert"
	context_label2 "github.com/eolinker/apinto/common/context-label"
	eoscContext "github.com/eolinker/eosc/eocontext"
	http_service "github.com/eolinker/eosc/eocontext/http-context"
)

func init() {
	driverCreate.Set(ai_convert.ModelTypeMusicTaskCommit, func(mt ai_convert.ModelType, c *Config) (ai_convert.IConverterDriver, error) {
		return NewMusicTaskCommit(provider, c.APIKey, c.BaseUrl, mt, 1*time.Minute)
	})
	driverCreate.Set(ai_convert.ModelTypeMusicTaskQuery, func(mt ai_convert.ModelType, c *Config) (ai_convert.IConverterDriver, error) {
		return NewMusicTaskQuery(provider, c.APIKey, c.BaseUrl, mt, 1*time.Minute)
	})
}

const (
	musicTaskCommitPath = "/music/generations/generation"
	musicTaskQueryPath  = "/music/tasks/%s"
)

var _ ai_convert.IConverterDriver = (*MusicTaskCommit)(nil)

func NewMusicTaskCommit(provider string, apikey string, base string, modelType ai_convert.ModelType, timeout time.Duration) (ai_convert.IConverterDriver, error) {
	c := &MusicTaskCommit{
		provider:  provider,
		apikey:    apikey,
		modelType: modelType,
		path:      musicTaskCommitPath,
	}
	if base == "" {
		base = baseUrl
	}
	balanceHandler, err := ai_convert.NewBalanceHandler(apikey, base, timeout)
	if err != nil {
		return nil, err
	}
	c.balanceHandler = balanceHandler
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	if u.Path != "" {
		c.path = fmt.Sprintf("/%s/%s", strings.Trim(u.Path, "/"), strings.Trim(c.path, "/"))
	}

	return c, nil
}

type MusicTaskCommit struct {
	provider       string
	apikey         string
	path           string
	modelType      ai_convert.ModelType
	balanceHandler eoscContext.BalanceHandler
}

func (v *MusicTaskCommit) Provider() string {
	return v.provider
}

func (v *MusicTaskCommit) ModelType() ai_convert.ModelType {
	return v.modelType
}

func (v *MusicTaskCommit) RequestConvert(ctx eoscContext.EoContext, extender map[string]interface{}) error {
	httpContext, err := http_service.Assert(ctx)
	if err != nil {
		return err
	}
	httpContext.Proxy().Header().SetHeader("Authorization", "Bearer "+v.apikey)
	httpContext.Proxy().URI().SetPath(v.path)
	if v.balanceHandler != nil {
		ctx.SetBalance(v.balanceHandler)
	}
	context_label2.SetBillingMode(ctx, context_label2.BillingModeTaskCreate)
	context_label2.SetDisableStream(ctx, true)
	context_label2.SetTaskIDSetFunc(ctx, func(ctx eoscContext.EoContext) error {
		httpContext, err := http_service.Assert(ctx)
		if err != nil {
			return err
		}
		body := httpContext.Response().GetBody()
		var resp MusicTaskCommitResponse
		err = json.Unmarshal(body, &resp)
		if err != nil {
			return err
		}
		if resp.Code != 200 {
			return fmt.Errorf("task commit failed, code: %d", resp.Code)
		}
		if len(resp.Data) == 0 {
			return fmt.Errorf("task commit failed, no task id returned")
		}
		context_label2.SetTaskID(ctx, resp.Data[0].TaskId)
		return nil
	})
	return nil
}

type MusicTaskCommitResponse struct {
	Data []*MusicTaskCommitData `json:"data"`
	Code int                    `json:"code"`
}

type MusicTaskCommitData struct {
	TaskId string `json:"task_id"`
	Status string `json:"status"`
}

func (v *MusicTaskCommit) ResponseConvert(ctx eoscContext.EoContext) error {
	return nil
}

var _ ai_convert.IConverterDriver = (*MusicTaskQuery)(nil)

func NewMusicTaskQuery(provider string, apikey string, base string, modelType ai_convert.ModelType, timeout time.Duration) (ai_convert.IConverterDriver, error) {
	c := &MusicTaskQuery{
		provider:  provider,
		apikey:    apikey,
		modelType: modelType,
		path:      musicTaskQueryPath,
	}
	if base == "" {
		base = baseUrl
	}
	balanceHandler, err := ai_convert.NewBalanceHandler(apikey, base, timeout)
	if err != nil {
		return nil, err
	}
	c.balanceHandler = balanceHandler
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	if u.Path != "" {
		pre := u.Path
		c.path = fmt.Sprintf("/%s/%s", strings.Trim(pre, "/"), strings.Trim(c.path, "/"))
	}

	return c, nil
}

type MusicTaskQuery struct {
	provider       string
	apikey         string
	path           string
	modelType      ai_convert.ModelType
	balanceHandler eoscContext.BalanceHandler
}

func (v *MusicTaskQuery) Provider() string {
	return v.provider
}

func (v *MusicTaskQuery) ModelType() ai_convert.ModelType {
	return v.modelType
}

func (v *MusicTaskQuery) RequestConvert(ctx eoscContext.EoContext, extender map[string]interface{}) error {
	httpContext, err := http_service.Assert(ctx)
	if err != nil {
		return err
	}
	taskId := context_label2.GetTaskID(ctx)
	httpContext.Proxy().Header().SetHeader("Authorization", "Bearer "+v.apikey)
	httpContext.Proxy().URI().SetPath(fmt.Sprintf(v.path, taskId))
	if v.balanceHandler != nil {
		ctx.SetBalance(v.balanceHandler)
	}
	context_label2.SetDisableStream(ctx, true)
	context_label2.SetBillingMode(ctx, context_label2.BillingModeTaskQuery)
	context_label2.SetTaskStatusParseFunc(ctx, func(ctx eoscContext.EoContext) (string, error) {
		httpContext, err := http_service.Assert(ctx)
		if err != nil {
			return "", err
		}
		body := httpContext.Response().GetBody()
		var resp TaskMusicQueryResponse
		err = json.Unmarshal(body, &resp)
		if err != nil {
			return "", err
		}
		body, _ = json.Marshal(resp)
		httpContext.Response().SetBody(body)
		if resp.Code != 200 {
			return context_label2.TaskStatusFailed, nil
		}
		switch strings.ToLower(resp.Status) {
		case "completed":
			return context_label2.TaskStatusSuccess, nil
		case "failed":
			return context_label2.TaskStatusFailed, nil
		case "in_progress", "created", "processing":
			return context_label2.TaskStatusRunning, nil
		}

		return context_label2.TaskStatusRunning, nil
	})
	return nil
}

func (v *MusicTaskQuery) ResponseConvert(ctx eoscContext.EoContext) error {
	return nil
}

type TaskMusicQueryResponse struct {
	Code        int         `json:"code"`
	Status      string      `json:"status"`
	Id          string      `json:"id"`
	Object      string      `json:"object"`
	Progress    int         `json:"progress"`
	Result      interface{} `json:"result"`
	CompletedAt int64       `json:"completed_at"`
	ExpiresAt   int64       `json:"expires_at"`
}
