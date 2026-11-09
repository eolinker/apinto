package gptptoto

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
		return NewVideoTaskQuery(provider, c.APIKey, c.BaseUrl, mt, 1*time.Minute)
	})
}

const (
	musicTaskCommitPath = "/%s/text-to-music"
	musicTaskQueryPath  = "/predictions/%s/result"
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
	path := fmt.Sprintf(v.path, ai_convert.GetAIModel(ctx))
	httpContext.Proxy().URI().SetPath(path)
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
		var resp TaskCommitResponse
		err = json.Unmarshal(body, &resp)
		if err != nil {
			return err
		}
		if resp.Code != 200 {
			return fmt.Errorf("task commit failed, code: %d, message: %s", resp.Code, resp.Message)
		}
		context_label2.SetTaskID(ctx, resp.Data.Id)
		return nil
	})
	return nil
}

type TaskCommitResponse struct {
	Data    *TaskData `json:"data"`
	Message string    `json:"message"`
	Code    int       `json:"code"`
}

type TaskData struct {
	Id     string   `json:"id"`
	Urls   TaskUrls `json:"urls"`
	Status string   `json:"status"`
	Attr   map[string]interface{}
}

func (t *TaskData) MarshalJSON() ([]byte, error) {
	tmp := make(map[string]interface{})
	tmp["id"] = t.Id
	tmp["status"] = t.Status
	tmp["urls"] = t.Urls
	for k, v := range t.Attr {
		tmp[k] = v
	}
	return json.Marshal(tmp)
}

func (t *TaskData) UnmarshalJSON(bytes []byte) error {
	tmp := make(map[string]interface{})
	err := json.Unmarshal(bytes, &tmp)
	if err != nil {
		return err
	}
	t.Id = tmp["id"].(string)
	t.Status = tmp["status"].(string)
	if val, ok := tmp["urls"]; ok {
		v, ok := val.(map[string]interface{})
		if ok {
			t.Urls.Get = v["get"].(string)
		}
	}
	delete(tmp, "id")
	delete(tmp, "status")
	delete(tmp, "urls")
	t.Attr = tmp
	return nil
}

type TaskUrls struct {
	Get string `json:"get"`
}

func (v *MusicTaskCommit) ResponseConvert(ctx eoscContext.EoContext) error {
	httpContext, err := http_service.Assert(ctx)
	if err != nil {
		return err
	}

	return bodySet(httpContext)
}

func bodySet(httpContext http_service.IHttpContext) error {
	body := httpContext.Response().GetBody()
	var resp TaskCommitResponse
	err := json.Unmarshal(body, &resp)
	if err != nil {
		return err
	}
	if resp.Code != 200 {
		return fmt.Errorf("task commit failed, code: %d, message: %s", resp.Code, resp.Message)
	}
	isFailed := ensureFailure(httpContext)
	if !isFailed {
		u := httpContext.Request().URI()
		addr := fmt.Sprintf("%s://%s/%s/", u.Scheme(), u.Host(), ai_convert.GetAIProvider(httpContext))
		httpContext.Request().URI().Host()
		resp.Data.Urls.Get = strings.Replace(resp.Data.Urls.Get, "https://gptproto.com/api/v3/", addr, -1)
	}
	body, _ = json.Marshal(resp)
	httpContext.Response().SetBody(body)
	return nil
}

var _ ai_convert.IConverterDriver = (*MusicTaskQuery)(nil)

func NewVideoTaskQuery(provider string, apikey string, base string, modelType ai_convert.ModelType, timeout time.Duration) (ai_convert.IConverterDriver, error) {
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
		if index := strings.LastIndex(u.Path, "/api/v3"); index != -1 {
			pre = u.Path[:index+7]
		}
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
		var resp TaskCommitResponse
		err = json.Unmarshal(body, &resp)
		if err != nil {
			return "", err
		}
		if resp.Code != 200 {
			return context_label2.TaskStatusFailed, nil
		}
		switch strings.ToLower(resp.Data.Status) {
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
	httpContext, err := http_service.Assert(ctx)
	if err != nil {
		return err
	}
	return bodySet(httpContext)
}
