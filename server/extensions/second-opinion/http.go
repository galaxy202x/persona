package secondopinion

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/nwverse/persona/sdk/go/wire"
)

const maxHTTPReviewBodyBytes = 1 << 20

type card struct {
	Kind   string                `json:"kind"`
	PlanID string                `json:"plan_id,omitempty"`
	TodoID string                `json:"todo_id,omitempty"`
	Lang   string                `json:"lang"`
	Result *wire.ReviewRunResult `json:"result,omitempty"`
}

type reviewInstructions struct {
	Instructions    string `json:"instructions"`
	MaxOutputTokens int    `json:"max_output_tokens"`
}

func routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/modules/second-opinion/review", func(out http.ResponseWriter, req *http.Request) {
		body := req.Body
		if body == nil {
			body = http.NoBody
		}
		var data card
		decoder := json.NewDecoder(http.MaxBytesReader(out, body, maxHTTPReviewBodyBytes))
		decoder.DisallowUnknownFields()
		err := decoder.Decode(&data)
		if err == nil {
			var extra json.RawMessage
			if trailErr := decoder.Decode(&extra); !errors.Is(trailErr, io.EOF) {
				err = trailErr
				if err == nil {
					err = errors.New("unexpected trailing JSON")
				}
			}
		}
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				out.WriteHeader(http.StatusRequestEntityTooLarge)
				return
			}
			out.WriteHeader(http.StatusBadRequest)
			return
		}
		input := request{Kind: data.Kind, PlanID: data.PlanID, TodoID: data.TodoID}
		if !input.valid() {
			out.WriteHeader(http.StatusBadRequest)
			return
		}
		lang := language(data.Lang)
		if data.Result == nil {
			writeJSON(out, reviewInstructions{
				Instructions:    buildSystemPrompt(input.Kind, lang),
				MaxOutputTokens: 16384,
			})
			return
		}
		report, err := input.report(*data.Result, lang)
		if errors.Is(err, errUnusableReply) {
			out.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		if err != nil {
			out.WriteHeader(http.StatusBadGateway)
			return
		}
		writeJSON(out, report)
	})
	return mux
}

func writeJSON(out http.ResponseWriter, value any) {
	raw, err := json.Marshal(value)
	if err != nil {
		out.WriteHeader(http.StatusInternalServerError)
		return
	}
	out.Header().Set("Content-Type", "application/json")
	_, _ = out.Write(append(raw, '\n'))
}
