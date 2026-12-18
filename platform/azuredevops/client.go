// Package azuredevops implements the Azure DevOps Services REST API (7.1).
package azuredevops

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"go.kenn.io/forge/platform"
)

const (
	apiVersion = "7.1"
	pageSize   = 100
	maxPages   = 100
)

type Client struct {
	host    string
	baseURL string
	http    *http.Client
	rate    platform.RateObserver
}

func NewClient(host string, source platform.CredentialSource, transport http.RoundTripper, rate platform.RateObserver) (*Client, error) {
	if host != platform.DefaultAzureDevOpsHost || transport == nil {
		return nil, &platform.Error{Code: platform.ErrCodeInvalidArgument, Field: "platform_host"}
	}
	base := "https://" + host
	return &Client{host: host, baseURL: base, rate: rate, http: &http.Client{
		Timeout: 30 * time.Second,
		// A redirect means Azure sent us to a sign-in page; surface it as a 3xx.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: platform.AuthTransport{
			Source: source, Base: transport, AllowedOrigin: base, RetryOnUnauthorized: true, SetHeader: setAuthHeader,
		},
	}}, nil
}

// setAuthHeader sends an Entra access token (a JWT) as Bearer and anything
// else, a personal access token, as Basic with an empty username.
func setAuthHeader(r *http.Request, token string) {
	if parts := strings.Split(token, "."); len(parts) == 3 && parts[0] != "" && parts[1] != "" && parts[2] != "" {
		platform.BearerAuthHeader(r, token)
		return
	}
	r.SetBasicAuth("", token)
}

func (*Client) Platform() platform.Kind { return platform.KindAzureDevOps }
func (c *Client) Host() string          { return c.host }
func (*Client) Capabilities() platform.Capabilities {
	return platform.Capabilities{
		ReadRepositories: true, ReadMergeRequests: true, ReadComments: true, ReadCI: true, ReadAuthenticatedUser: true,
		CommentMutation: true, ThreadReply: true, ReadReviewThreads: true, ReviewThreadResolution: true,
		ReviewMutation: true, ReviewDraftMutation: true, MergeMutation: true, MutationHeadBinding: true,
		SupportedReviewActions: []platform.ReviewAction{platform.ReviewActionComment, platform.ReviewActionApprove, platform.ReviewActionRequestChanges},
	}
}

// orgURL is the organization-level API root.
func (c *Client) orgURL(org string) string {
	return c.baseURL + "/" + url.PathEscape(org) + "/_apis"
}

// projectURL validates ref's owner ("org/project") and returns the project API root.
// It checks only platform, host, and owner so project-level calls need no repo name.
func (c *Client) projectURL(ref platform.RepoRef) (string, error) {
	if ref.Platform != c.Platform() || ref.Host != c.host {
		return "", &platform.Error{Code: platform.ErrCodeInvalidRepoRef}
	}
	parts := strings.Split(ref.Owner, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", &platform.Error{Code: platform.ErrCodeInvalidRepoRef}
	}
	return c.baseURL + "/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1]) + "/_apis", nil
}

// repoURL validates ref and returns its Git repository API URL.
func (c *Client) repoURL(ref platform.RepoRef) (string, error) {
	if err := platform.ValidateCanonicalRepoRef(ref); err != nil {
		return "", err
	}
	u, err := c.projectURL(ref)
	if err != nil {
		return "", err
	}
	return u + "/git/repositories/" + url.PathEscape(ref.Name), nil
}

type apiError struct {
	Message string `json:"message"`
	TypeKey string `json:"typeKey"`
}

func request[T any](ctx context.Context, c *Client, method, rawURL string, body any) (T, error) {
	return send[T](ctx, c, method, rawURL, body, true)
}

// send is request with control over the default api-version; connectionData
// has no documented 7.1 and is called without one.
func send[T any](ctx context.Context, c *Client, method, rawURL string, body any, withVersion bool) (T, error) {
	var result T
	var data []byte
	var err error
	if body != nil {
		if data, err = json.Marshal(body); err != nil {
			return result, err
		}
	}
	if withVersion && !strings.Contains(rawURL, "api-version=") {
		sep := "?"
		if strings.Contains(rawURL, "?") {
			sep = "&"
		}
		rawURL += sep + "api-version=" + apiVersion
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, bytes.NewReader(data))
	if err != nil {
		return result, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-TFS-FedAuthRedirect", "Suppress")
	resp, err := c.http.Do(req)
	if err != nil {
		return result, err
	}
	defer resp.Body.Close()
	if c.rate != nil {
		c.observeRate(resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return result, c.statusError(resp)
	}
	// An empty 2xx (a DELETE's 200 or 204) is the zero value; sign-in pages
	// arrive as 3xx, so a non-empty non-JSON 2xx body is still an error.
	raw, err := io.ReadAll(resp.Body)
	if err != nil || len(raw) == 0 {
		return result, err
	}
	return result, json.Unmarshal(raw, &result)
}

func (c *Client) statusError(resp *http.Response) error {
	var detail apiError
	// Redirect bodies are HTML sign-in pages; only JSON error bodies are read.
	if resp.StatusCode >= 400 {
		_ = json.UnmarshalRead(resp.Body, &detail)
	}
	var code platform.PlatformErrorCode
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		code = platform.ErrCodePermissionDenied
	case resp.StatusCode == http.StatusBadRequest:
		code = platform.ErrCodeInvalidArgument
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		code = platform.ErrCodePermissionDenied
	case resp.StatusCode == http.StatusNotFound:
		code = platform.ErrCodeNotFound
	case resp.StatusCode == http.StatusConflict && detail.TypeKey == "GitPullRequestStaleException":
		code = platform.ErrCodeStaleState
	case resp.StatusCode == http.StatusConflict:
		code = platform.ErrCodeConflict
	case resp.StatusCode == http.StatusTooManyRequests:
		code = platform.ErrCodeRateLimited
	default:
		code = platform.ErrCodeTransient
	}
	msg := resp.Status
	if detail.Message != "" {
		msg += ": " + detail.Message
	}
	return &platform.Error{Code: code, Provider: c.Platform(), PlatformHost: c.host, Err: errors.New(msg)}
}

type listPage[T any] struct {
	Value []T `json:"value"`
}

// pages reads a $top/$skip list to completion: a short page ends it. Lists
// that Azure returns unpaged (repositories) use request directly.
func pages[T any](ctx context.Context, c *Client, rawURL string) ([]T, error) {
	rows := []T{}
	sep := "?"
	if strings.Contains(rawURL, "?") {
		sep = "&"
	}
	for i := range maxPages {
		p, err := request[listPage[T]](ctx, c, http.MethodGet, rawURL+sep+"$top="+strconv.Itoa(pageSize)+"&$skip="+strconv.Itoa(i*pageSize), nil)
		if err != nil {
			return nil, err
		}
		rows = append(rows, p.Value...)
		if len(p.Value) < pageSize {
			return rows, nil
		}
	}
	return nil, &platform.Error{Code: platform.ErrCodePageLimit, Provider: c.Platform()}
}

// A 429 proves exhaustion; Azure's reset header is not relied on, so the
// observer's unknown-reset policy supplies the pause.
func (c *Client) observeRate(status int) {
	c.rate.RecordRequest()
	if status == http.StatusTooManyRequests {
		c.rate.UpdateFromRate(platform.Rate{Remaining: 0, Limit: -1})
	} else if status >= 200 && status < 300 {
		c.rate.UpdateFromRate(platform.Rate{Remaining: -1, Limit: -1})
	}
}

var _ platform.RepositoryReader = (*Client)(nil)
