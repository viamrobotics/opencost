package costmodel

import (
	"errors"
	"testing"
	"time"

	"github.com/opencost/opencost/core/pkg/source"
	"github.com/opencost/opencost/core/pkg/util"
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

// localDiskTestProvider prices local disks by their nodes' "boot_disk" label.
type localDiskTestProvider struct {
	localStorageTestProvider
	prices map[string]float64
}

func (p *localDiskTestProvider) LocalDiskPricing(nodeLabels map[string]string) (float64, bool) {
	price, ok := p.prices[nodeLabels["boot_disk"]]
	return price, ok
}

func TestLocalDiskPricePerGBHr(t *testing.T) {
	pricer := &localDiskTestProvider{prices: map[string]float64{"fast": 0.5, "free": 0}}
	const fallback = 0.25

	assert.Equal(t, 0.5, localDiskPricePerGBHr(pricer, map[string]string{"boot_disk": "fast"}, fallback))
	assert.Equal(t, 0.0, localDiskPricePerGBHr(pricer, map[string]string{"boot_disk": "free"}, fallback), "a zero price is a price")
	assert.Equal(t, fallback, localDiskPricePerGBHr(pricer, map[string]string{"boot_disk": "unknown"}, fallback))
	assert.Equal(t, fallback, localDiskPricePerGBHr(pricer, nil, fallback))
	assert.Equal(t, fallback, localDiskPricePerGBHr(nil, map[string]string{"boot_disk": "fast"}, fallback))
}

func TestClusterDisks_LocalDiskPricing(t *testing.T) {
	const gib = 1024 * 1024 * 1024
	start := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)

	ds := source.NewMockOpenCostDataSource()
	ds.ResolutionValue = time.Minute
	nodes := []string{"typed", "untyped", "unlabeled"}
	var bytesRes []*source.LocalStorageBytesResult
	var minsRes []*source.LocalStorageActiveMinutesResult
	for _, node := range nodes {
		bytesRes = append(bytesRes, &source.LocalStorageBytesResult{
			Cluster: "c1", Instance: node, Device: "/dev/sda1", Data: []*util.Vector{{Value: 100 * gib}},
		})
		minsRes = append(minsRes, &source.LocalStorageActiveMinutesResult{
			Cluster: "c1", Node: node, ProviderID: "gce://p/z/" + node,
			Data: []*util.Vector{{Timestamp: float64(start.Unix())}, {Timestamp: float64(end.Unix())}},
		})
	}
	ds.Querier.SetOverride(source.QueryLocalStorageBytes, bytesRes)
	ds.Querier.SetOverride(source.QueryLocalStorageActiveMinutes, minsRes)
	ds.Querier.SetOverride(source.QueryNodeLabels, []*source.NodeLabelsResult{
		{Cluster: "c1", Node: "typed", Labels: map[string]string{"boot_disk": "fast"}},
		{Cluster: "c1", Node: "untyped", Labels: map[string]string{"boot_disk": "unknown"}},
	})

	cfg := &models.CustomPricing{LocalStorage: "0.25"}

	t.Run("provider prices disks by node labels", func(t *testing.T) {
		cp := &localDiskTestProvider{localStorageTestProvider: localStorageTestProvider{cfg: cfg}, prices: map[string]float64{"fast": 0.5}}
		disks, err := ClusterDisks(ds, cp, start, end)
		assert.NoError(t, err)
		assert.InDelta(t, 100*0.5, disks[DiskIdentifier{"c1", "typed"}].Cost, 1e-9)
		assert.InDelta(t, 100*0.25, disks[DiskIdentifier{"c1", "untyped"}].Cost, 1e-9, "unknown type falls back to localStorage")
		assert.InDelta(t, 100*0.25, disks[DiskIdentifier{"c1", "unlabeled"}].Cost, 1e-9, "no labels falls back to localStorage")
	})

	t.Run("provider without LocalDiskPricer uses localStorage", func(t *testing.T) {
		disks, err := ClusterDisks(ds, &localStorageTestProvider{cfg: cfg}, start, end)
		assert.NoError(t, err)
		for _, node := range nodes {
			assert.InDelta(t, 100*0.25, disks[DiskIdentifier{"c1", node}].Cost, 1e-9, node)
		}
	})
}

// With custom pricing enabled, a configured localStorage price is the user's price for every
// local disk, as custom CPU, RAM and GPU prices override the provider's node prices.
func TestClusterDisks_CustomLocalStorageOverridesProvider(t *testing.T) {
	const gib = 1024 * 1024 * 1024
	start := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)

	ds := source.NewMockOpenCostDataSource()
	ds.ResolutionValue = time.Minute
	ds.Querier.SetOverride(source.QueryLocalStorageBytes, []*source.LocalStorageBytesResult{
		{Cluster: "c1", Instance: "typed", Device: "/dev/sda1", Data: []*util.Vector{{Value: 100 * gib}}},
	})
	ds.Querier.SetOverride(source.QueryLocalStorageActiveMinutes, []*source.LocalStorageActiveMinutesResult{
		{Cluster: "c1", Node: "typed", ProviderID: "gce://p/z/typed",
			Data: []*util.Vector{{Timestamp: float64(start.Unix())}, {Timestamp: float64(end.Unix())}}},
	})
	ds.Querier.SetOverride(source.QueryNodeLabels, []*source.NodeLabelsResult{
		{Cluster: "c1", Node: "typed", Labels: map[string]string{"boot_disk": "fast"}},
	})
	pricer := func(cfg *models.CustomPricing) models.Provider {
		return &localDiskTestProvider{localStorageTestProvider: localStorageTestProvider{cfg: cfg}, prices: map[string]float64{"fast": 0.5}}
	}

	testCases := map[string]struct {
		cfg *models.CustomPricing
		exp float64
	}{
		"custom pricing with localStorage wins": {cfg: &models.CustomPricing{CustomPricesEnabled: "true", LocalStorage: "0.25"}, exp: 0.25},
		"custom pricing with localStorage 0":    {cfg: &models.CustomPricing{CustomPricesEnabled: "true", LocalStorage: "0"}, exp: 0},
		"custom pricing without localStorage":   {cfg: &models.CustomPricing{CustomPricesEnabled: "true"}, exp: 0.5},
		"custom pricing off":                    {cfg: &models.CustomPricing{LocalStorage: "0.25"}, exp: 0.5},
	}
	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			disks, err := ClusterDisks(ds, pricer(tc.cfg), start, end)
			assert.NoError(t, err)
			assert.InDelta(t, 100*tc.exp, disks[DiskIdentifier{"c1", "typed"}].Cost, 1e-9)
		})
	}
}

// The provider's price is for the node's boot disk, but ClusterDisks keeps a node's largest
// device. Only when the node has a single device is that device known to be the boot disk;
// otherwise (e.g. a mounted 375 GiB local SSD next to a 100 GiB boot disk) it gets the
// configured local storage price.
func TestClusterDisks_LocalDiskPricingOnlyForSingleDevice(t *testing.T) {
	const gib = 1024 * 1024 * 1024
	start := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)

	ds := source.NewMockOpenCostDataSource()
	ds.ResolutionValue = time.Minute
	ds.Querier.SetOverride(source.QueryLocalStorageBytes, []*source.LocalStorageBytesResult{
		{Cluster: "c1", Instance: "boot-only", Device: "/dev/sda1", Data: []*util.Vector{{Value: 100 * gib}}},
		{Cluster: "c1", Instance: "with-ssd", Device: "/dev/sda1", Data: []*util.Vector{{Value: 100 * gib}}},
		{Cluster: "c1", Instance: "with-ssd", Device: "/dev/nvme0n1", Data: []*util.Vector{{Value: 375 * gib}}},
	})
	var minsRes []*source.LocalStorageActiveMinutesResult
	var labelsRes []*source.NodeLabelsResult
	for _, node := range []string{"boot-only", "with-ssd"} {
		minsRes = append(minsRes, &source.LocalStorageActiveMinutesResult{
			Cluster: "c1", Node: node, ProviderID: "gce://p/z/" + node,
			Data: []*util.Vector{{Timestamp: float64(start.Unix())}, {Timestamp: float64(end.Unix())}},
		})
		labelsRes = append(labelsRes, &source.NodeLabelsResult{Cluster: "c1", Node: node, Labels: map[string]string{"boot_disk": "fast"}})
	}
	ds.Querier.SetOverride(source.QueryLocalStorageActiveMinutes, minsRes)
	ds.Querier.SetOverride(source.QueryNodeLabels, labelsRes)

	cp := &localDiskTestProvider{localStorageTestProvider: localStorageTestProvider{cfg: &models.CustomPricing{LocalStorage: "0.25"}}, prices: map[string]float64{"fast": 0.5}}
	disks, err := ClusterDisks(ds, cp, start, end)
	assert.NoError(t, err)
	assert.InDelta(t, 100*0.5, disks[DiskIdentifier{"c1", "boot-only"}].Cost, 1e-9, "single device is the boot disk")
	withSSD := disks[DiskIdentifier{"c1", "with-ssd"}]
	assert.InDelta(t, float64(375*gib), withSSD.Bytes, 1, "largest device is kept, as before")
	assert.InDelta(t, 375*0.25, withSSD.Cost, 1e-9, "not known to be the boot disk: localStorage price")
}
