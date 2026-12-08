package costmodel

import (
	"errors"
	"testing"

	"github.com/opencost/opencost/pkg/cloud/models"
	"github.com/opencost/opencost/pkg/cloud/utils"
	"github.com/stretchr/testify/assert"
)

// localStorageTestProvider is a mockProvider whose custom pricing can be set.
type localStorageTestProvider struct {
	mockProvider
	cfg *models.CustomPricing
	err error
}

func (p *localStorageTestProvider) GetConfig() (*models.CustomPricing, error) {
	return p.cfg, p.err
}

func TestLocalStoragePricePerGBHr(t *testing.T) {
	withLocalStorage := func(v string) models.Provider {
		return &localStorageTestProvider{cfg: &models.CustomPricing{Storage: "0.00005479452", LocalStorage: v}}
	}

	testCases := map[string]struct {
		provider models.Provider
		exp      float64
	}{
		"nil provider":              {provider: nil, exp: defaultLocalStoragePricePerGBHr},
		"config error":              {provider: &localStorageTestProvider{err: errors.New("boom")}, exp: defaultLocalStoragePricePerGBHr},
		"nil config":                {provider: &localStorageTestProvider{}, exp: defaultLocalStoragePricePerGBHr},
		"unset keeps the default":   {provider: withLocalStorage(""), exp: defaultLocalStoragePricePerGBHr},
		"configured (pd-balanced)":  {provider: withLocalStorage("0.000150685"), exp: 0.000150685},
		"explicitly free":           {provider: withLocalStorage("0"), exp: 0},
		"invalid falls back":        {provider: withLocalStorage("not-a-number"), exp: defaultLocalStoragePricePerGBHr},
		"negative falls back":       {provider: withLocalStorage("-1"), exp: defaultLocalStoragePricePerGBHr},
		"NaN falls back":            {provider: withLocalStorage("NaN"), exp: defaultLocalStoragePricePerGBHr},
		"storage alone is not used": {provider: &localStorageTestProvider{cfg: &models.CustomPricing{Storage: "0.000150685"}}, exp: defaultLocalStoragePricePerGBHr},
	}
	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			assert.InDelta(t, tc.exp, localStoragePricePerGBHr(tc.provider), 1e-15)
		})
	}
}

// The custom pricing ConfigMap and the config API title-case keys before setting fields,
// so "localStorage" must reach the LocalStorage field.
func TestLocalStorageCustomPricingKey(t *testing.T) {
	cp := &models.CustomPricing{}
	assert.NoError(t, models.SetCustomPricingField(cp, utils.ToTitle.String("localStorage"), "0.000150685"))
	assert.Equal(t, "0.000150685", cp.LocalStorage)
}
