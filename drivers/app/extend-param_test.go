package app

import (
	"encoding/json"
	"fmt"
	"net/url"
	"testing"

	"github.com/eolinker/apinto/application"
	http_context "github.com/eolinker/apinto/node/http-context"
	"github.com/valyala/fasthttp"
)

func TestAdditionalBodyParamConflict(t *testing.T) {
	for _, contentType := range []string{http_context.JSON, http_context.FormData} {
		t.Run(contentType, func(t *testing.T) {
			for _, tt := range []struct {
				name, conflict, original, want string
				wantErr                        bool
			}{
				{name: "default overwrites", original: "client", want: "configured"},
				{name: "convert overwrites", conflict: conflictConvert, original: "client", want: "configured"},
				{name: "origin preserves", conflict: conflictOrigin, original: "client", want: "client"},
				{name: "origin adds missing", conflict: conflictOrigin, want: "configured"},
				{name: "error rejects existing", conflict: conflictError, original: "client", wantErr: true},
				{name: "error adds missing", conflict: conflictError, want: "configured"},
			} {
				t.Run(tt.name, func(t *testing.T) {
					req := &fasthttp.RequestCtx{}
					req.Request.Header.SetMethod(fasthttp.MethodPost)
					req.Request.Header.SetContentType(contentType)
					if contentType == http_context.JSON {
						body := `{"other":"unchanged"}`
						if tt.original != "" {
							body = fmt.Sprintf(`{"other":"unchanged","key":%q}`, tt.original)
						}
						req.Request.SetBodyString(body)
					} else {
						form := url.Values{"other": {"unchanged"}}
						if tt.original != "" {
							form.Set("key", tt.original)
						}
						req.Request.SetBodyString(form.Encode())
					}
					ctx := http_context.NewContext(req, 80)
					defer ctx.FastFinish()

					err := newAdditionalParam([]*Additional{{
						Position: application.PositionBody,
						Key:      "key",
						Value:    "configured",
						Conflict: tt.conflict,
					}}).Execute(ctx)
					if tt.wantErr {
						want := fmt.Sprintf(errorExist, application.PositionBody, "key")
						if err == nil || err.Error() != want {
							t.Fatalf("Execute() error = %v, want %q", err, want)
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}

					var got, other string
					if contentType == http_context.JSON {
						var body map[string]string
						if err := json.Unmarshal(req.Request.Body(), &body); err != nil {
							t.Fatal(err)
						}
						got, other = body["key"], body["other"]
					} else {
						form, err := url.ParseQuery(string(req.Request.Body()))
						if err != nil {
							t.Fatal(err)
						}
						got, other = form.Get("key"), form.Get("other")
					}
					if got != tt.want || other != "unchanged" {
						t.Fatalf("body key = %q, other = %q; want %q and %q", got, other, tt.want, "unchanged")
					}
				})
			}
		})
	}
}
