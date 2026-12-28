package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"maps"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

// A personal machine can use either of the two existing Codex logins.
// A missing personal key must never cause a fallback to the machine login.
func (inv *RunnerInvocation) ValidDeliveryCodexAuth() bool {
	switch inv.CredentialSource {
	case RuntimeAuthLocal:
		return inv.CodexAPIKey == "" && inv.CodexBaseURL == ""
	case RuntimeAuthPersonal:
		return strings.TrimSpace(inv.CodexAPIKey) != ""
	default:
		return false
	}
}

// The reviewed outcome is independent of selectors and browser actions.
type DeliveryCriterion struct {
	Series   *DeliverySeries `json:"series,omitempty"`
	Mode     string          `json:"mode"`
	Inputs   []string        `json:"inputs"`
	Control  string          `json:"control"`
	Expected string          `json:"expected"`
	Response string          `json:"response,omitempty"`
}

var deliveryResponse = regexp.MustCompile(`^(GET|POST|PATCH|PUT|DELETE) /[^ ?#]* [24][0-9]{2}$`)

var createFailure = regexp.MustCompile(`^POST /[^/ ?#\\\s][^ ?#\\\s]* 503$`)

// RequiresRecovery is limited to declared failed creates with a new key.
func (c DeliveryCriterion) RequiresRecovery() bool {
	return c.Mode == "change" && len(c.Inputs) > 0 && strings.TrimSpace(c.Inputs[0]) != "" && createFailure.MatchString(c.Response)
}

func (c DeliveryCriterion) Valid() bool {
	if c.Inputs == nil || len(c.Inputs) > 50 || strings.TrimSpace(c.Control) == "" || strings.TrimSpace(c.Expected) == "" || len(c.Control) > 256 || len(c.Expected) > 1024 || c.Response != "" && !deliveryResponse.MatchString(c.Response) && !c.RequiresRecovery() {
		return false
	}
	for _, v := range c.Inputs {
		if len(v) > 512 {
			return false
		}
	}
	if c.Series != nil && !c.validSeries() {
		return false
	}
	switch c.Mode {
	case "change":
		return true
	case "unchanged":
		return c.Response == ""
	case "restart":
		return slices.Contains(c.Inputs, c.Expected)
	}
	return false
}

func (v DeliveryVerification) ValidCriteria() bool {
	if len(v.Criteria) != len(v.Cases) || len(v.Cases) > 30 {
		return false
	}
	seen := map[string]bool{}
	restart := 0
	for _, id := range v.Cases {
		c := v.Criteria[id]
		raw, _ := json.Marshal(c)
		if !c.Valid() || seen[string(raw)] || c.RequiresRecovery() && restart == 0 {
			return false
		}
		seen[string(raw)] = true
		if c.Mode == "restart" {
			restart++
		}
	}
	return restart == 1
}

var deliveryCaseHeading = regexp.MustCompile("(?m)^## +\\[([A-Za-z0-9_-]{1,64})\\] +[^\\r\\n]+")

var deliveryCriterionLine = regexp.MustCompile(`(?m)^验收条件 +([^\r\n]+)`)

// BindReviewedCriteria checks the same definitions before gate submission and on receipt.
func BindReviewedCriteria(v *DeliveryVerification, files []Artifact) error {
	v.Criteria = map[string]DeliveryCriterion{}
	for _, a := range files {
		if strings.HasPrefix(a.Path, "delivery/confirmed/cases/") {
			cases := deliveryCaseHeading.FindAllStringSubmatch(a.Content, -1)
			if len(cases) == 0 || len(cases) != strings.Count("\n"+a.Content, "\n## ") {
				return errors.New("每个已审用例必须有唯一二级编号标题")
			}
			parts := deliveryCaseHeading.Split(a.Content, -1)
			for i, c := range cases {
				if _, seen := v.Criteria[c[1]]; seen {
					return errors.New("已审用例编号重复")
				}
				var condition DeliveryCriterion
				lines := deliveryCriterionLine.FindAllStringSubmatch(parts[i+1], -1)
				if len(lines) != 1 {
					return errors.New("每项已审用例必须有一行验收条件")
				}
				decoder := json.NewDecoder(strings.NewReader(lines[0][1]))
				decoder.DisallowUnknownFields()
				if !json.Valid([]byte(lines[0][1])) || decoder.Decode(&condition) != nil || !condition.Valid() {
					return fmt.Errorf("用例 %s 验收条件无效，请核对 mode、输入、控件、预期和响应限制", c[1])
				}
				v.Criteria[c[1]] = condition
				v.Cases = append(v.Cases, c[1])
			}
		}
	}
	slices.Sort(v.Cases)
	if !v.ValidCriteria() {
		return errors.New("验收条件必须唯一且含一个重启场景，按编号将新增失败恢复排在重启之后")
	}
	return nil
}

// DeliveryVerification is frozen by the engine, never read from the checkout.
type DeliveryVerification struct {
	Project, Issue, Workspace, Run, Runner, Repository, Commit, Inputs string
	Attempt                                                            int
	Cases                                                              []string
	Criteria                                                           map[string]DeliveryCriterion
	// On the environment step, identify a retained, previously tested service.
	Receipt, TestTask string
}

// CreateRecovery contains runner observations, never planner-supplied results.
type CreateRecovery struct {
	Counts        []int    `json:"counts"`
	Read          string   `json:"read"`
	Code          string   `json:"code"`
	Body          string   `json:"body"`
	RetryBody     string   `json:"retryBody"`
	ReadRecovered string   `json:"readRecovered"`
	Row           []string `json:"row"`
	Locked        bool     `json:"locked"`
}

type DeliveryCaseEvidence struct {
	Trace        *DeliveryTrace    `json:"trace,omitempty"`
	Recovery     *CreateRecovery   `json:"recovery,omitempty"`
	ID           string            `json:"id"`
	Actions      json.RawMessage   `json:"actions"`
	Assertions   []string          `json:"assertions"`
	Requests     []string          `json:"requests"`
	Screenshot   []byte            `json:"screenshot"`
	Observed     DeliveryCriterion `json:"observed"`
	Initial      *string           `json:"initial"`
	Intermediate []byte            `json:"intermediate,omitempty"`
	ReadBefore   string            `json:"readBefore,omitempty"`
	ReadAfter    string            `json:"readAfter,omitempty"`
}

type DeliveryEvidence struct {
	BuildCommand     []string               `json:"buildCommand"`
	BuildOutputSHA   string                 `json:"buildOutputSha"`
	AppImage         string                 `json:"appImage"`
	BrowserImage     string                 `json:"browserImage"`
	Verification     DeliveryVerification   `json:"verification"`
	Task             string                 `json:"task"`
	Versions         map[string]string      `json:"versions"`
	Port             int                    `json:"port"`
	Total            int                    `json:"total"`
	Executed         int                    `json:"executed"`
	Defects          []string               `json:"defects"`
	Cases            []DeliveryCaseEvidence `json:"cases"`
	Build            string                 `json:"build"`
	Before           string                 `json:"before"`
	After            string                 `json:"after"`
	RestartCase      string                 `json:"restartCase"`
	BeforeScreenshot []byte                 `json:"beforeScreenshot"`
}

func (v DeliveryVerification) Matches(w DeliveryVerification) bool {
	return v.Project != "" && v.Project == w.Project && v.Issue != "" && v.Issue == w.Issue && v.Workspace != "" && v.Workspace == w.Workspace && v.Run != "" && v.Run == w.Run && v.Runner != "" && v.Runner == w.Runner && v.Repository != "" && v.Repository == w.Repository && v.Commit != "" && v.Commit == w.Commit && v.Attempt > 0 && v.Attempt == w.Attempt && len(v.Inputs) == 64 && v.Inputs == w.Inputs && len(v.Cases) > 0 && slices.Equal(v.Cases, w.Cases) && v.ValidCriteria() && reflect.DeepEqual(v.Criteria, w.Criteria)
}

var observedResponse = regexp.MustCompile(`^(GET|HEAD|OPTIONS|POST|PUT|PATCH|DELETE|READ) \S+ ([1-5][0-9]{2})$`)

func (c DeliveryCaseEvidence) validResponses(criterion DeliveryCriterion) bool {
	recovery := criterion.RequiresRecovery()
	if recovery != (c.Recovery != nil) {
		return false
	}
	var sequence []string
	for _, line := range c.Requests {
		parts := observedResponse.FindStringSubmatch(line)
		if parts == nil || parts[2][0] == '5' && (!recovery || line != criterion.Response) {
			return false
		}
		if recovery && parts[1] != "GET" && parts[1] != "HEAD" && parts[1] != "OPTIONS" {
			sequence = append(sequence, line)
		}
	}
	if !recovery {
		return true
	}
	proof := c.Recovery
	path := strings.Split(criterion.Response, " ")[1]
	u, err := url.ParseRequestURI(proof.Read)
	if err != nil || u.IsAbs() || u.Host != "" || u.EscapedPath() != path || strings.HasPrefix(path, "//") || !proof.Locked || strings.TrimSpace(proof.Code) == "" {
		return false
	}
	digest := func(s string) bool { return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == "" }
	if !slices.Equal(proof.Counts, []int{0, 0, 1}) || !digest(proof.Body) || proof.Body != proof.RetryBody || !digest(c.ReadBefore) || c.ReadBefore != c.ReadAfter || !digest(proof.ReadRecovered) || proof.ReadRecovered == c.ReadBefore || !slices.Equal(proof.Row, criterion.Inputs) {
		return false
	}
	check := "READ " + proof.Read + " 200"
	success := "POST " + path + " 201"
	if !slices.Equal(sequence, []string{check, criterion.Response, check, success, check}) {
		return false
	}
	return slices.Contains(c.Assertions, criterion.Response) && slices.Contains(c.Assertions, success) && slices.Contains(c.Assertions, "code "+proof.Code)
}

func (r DeliveryEvidence) Validate(want DeliveryVerification) error {
	invalid := errors.New("缺少本轮完整的逐案实测、断言、构建或重启证据")
	if len(r.BuildCommand) == 0 || len(r.BuildOutputSHA) != 64 || len(r.AppImage) != 71 || len(r.BrowserImage) != 71 || !r.Verification.Matches(want) || r.Task == "" || r.Port < 1024 || r.Port > 65535 || r.Total != len(want.Cases) || r.Executed != r.Total || len(r.Cases) != r.Total || r.Defects == nil || len(r.Defects) > 0 || !maps.Equal(r.Versions, map[string]string{want.Repository: want.Commit}) || len(r.Build) != 64 || len(r.Before) != 64 || r.Before != r.After || !slices.Contains(want.Cases, r.RestartCase) {
		return invalid
	}
	shotOK := func(b []byte) bool {
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(b))
		if err != nil || cfg.Width < 320 || cfg.Height < 200 || cfg.Width > 1920 || cfg.Height > 1200 {
			return false
		}
		_, err = jpeg.Decode(bytes.NewReader(b))
		return err == nil
	}
	if !shotOK(r.BeforeScreenshot) {
		return invalid
	}
	for i, c := range r.Cases {
		if c.ID != want.Cases[i] || len(c.Assertions) == 0 || len(c.Actions) == 0 || len(c.Requests) == 0 || !shotOK(c.Screenshot) {
			return invalid
		}
		criterion := want.Criteria[c.ID]
		if !c.validResponses(criterion) || !r.validateSeries(c, criterion) || c.Recovery != nil && !shotOK(c.Intermediate) || !reflect.DeepEqual(c.Observed, criterion) || (criterion.Mode == "restart") != (c.ID == r.RestartCase) || criterion.Response != "" && !slices.Contains(c.Requests, criterion.Response) {
			return invalid
		}
		if criterion.Mode == "unchanged" {
			if c.Initial == nil || *c.Initial != criterion.Expected || !shotOK(c.Intermediate) || len(c.ReadBefore) != 64 || c.ReadBefore != c.ReadAfter {
				return invalid
			}
		} else if c.Initial != nil && *c.Initial == criterion.Expected {
			return invalid
		}
		for _, a := range c.Assertions {
			if strings.TrimSpace(a) == "" {
				return invalid
			}
		}
	}
	return nil
}
