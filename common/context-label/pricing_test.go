package context_label

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

type mockLabelContext struct {
	mockHttpContext
}

func (m *mockLabelContext) SetLabel(key, value string) {
	if m.labels == nil {
		m.labels = make(map[string]string)
	}
	m.labels[key] = value
}

func TestPricingLabels_Extended(t *testing.T) {
	ctx := &mockLabelContext{mockHttpContext{labels: make(map[string]string)}}

	// CacheToken & CacheWrites
	SetCacheToken(ctx, "100")
	assert.Equal(t, "100", GetCacheToken(ctx))
	SetCacheWrites(ctx, "50")
	assert.Equal(t, "50", GetCacheWrites(ctx))

	// Recommender
	SetRecommender(ctx, "rec_user_001")
	assert.Equal(t, "rec_user_001", GetRecommender(ctx))

	// EnableExtraDiscount
	SetEnableExtraDiscount(ctx, true)
	assert.True(t, GetEnableExtraDiscount(ctx))
	SetEnableExtraDiscount(ctx, false)
	assert.False(t, GetEnableExtraDiscount(ctx))

	// EnableAgentRebate
	SetEnableAgentRebate(ctx, true)
	assert.True(t, GetEnableAgentRebate(ctx))

	// ActualDeduct & CostFloorApplied & Discount
	SetActualDeduct(ctx, "0.850000")
	assert.Equal(t, "0.850000", GetActualDeduct(ctx))
	SetCostFloorApplied(ctx, true)
	assert.True(t, GetCostFloorApplied(ctx))
	SetDiscount(ctx, "0.80")
	assert.Equal(t, "0.80", GetDiscount(ctx))
}
