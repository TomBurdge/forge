package azuredevops_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

type rateObservation struct {
	rate     platform.Rate
	requests int
}

func (r *rateObservation) RecordRequest()                    { r.requests++ }
func (r *rateObservation) UpdateFromRate(rate platform.Rate) { r.rate = rate }

func TestRateLimitPublishesExhaustionAndRecoversOnSuccess(t *testing.T) {
	observer := &rateObservation{}
	status := 429
	c := newClientWithRate(t, observer, func(*http.Request) fake { return fake{status: status, body: repoJSON} })
	_, err := c.GetRepository(t.Context(), ref)
	require.ErrorIs(t, err, platform.ErrRateLimited)
	assert.Equal(t, 0, observer.rate.Remaining)
	assert.Equal(t, -1, observer.rate.Limit)
	assert.True(t, observer.rate.Reset.IsZero())
	status = 200
	_, err = c.GetRepository(t.Context(), ref)
	require.NoError(t, err)
	assert.Equal(t, -1, observer.rate.Remaining)
	assert.Equal(t, 3, observer.requests) // the 429, then the repository and its merge policy
}
