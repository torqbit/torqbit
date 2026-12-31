package audit

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/monitor/armmonitor"
)

// Blob containers are read through Azure Resource Manager, which the
// built-in Reader role allows; the blobs themselves are never read. ARM has
// no per-container size, so each container shows the size of its storage
// account's blob data instead.

const azureStorageAPI = "2023-05-01"

type azureStorageAccount struct {
	ID       string             `json:"id"`
	Name     string             `json:"name"`
	Location string             `json:"location"`
	Kind     string             `json:"kind"`
	Tags     map[string]*string `json:"tags"`
}

type azureBlobContainer struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Properties struct {
		PublicAccess     string     `json:"publicAccess"`
		LastModifiedTime *time.Time `json:"lastModifiedTime"`
		Deleted          bool       `json:"deleted"`
	} `json:"properties"`
}

// listBlobContainers lists the blob containers of every storage account in
// sub. A failure in one account keeps the others.
func (s *AzureScanner) listBlobContainers(ctx context.Context, sub string) ([]*Resource, error) {
	c, err := arm.NewClient("torqbit.audit", "v1.0.0", s.cred, s.opts)
	if err != nil {
		return nil, err
	}
	var accounts []azureStorageAccount
	if err := armList(ctx, c, "/subscriptions/"+sub+"/providers/Microsoft.Storage/storageAccounts", &accounts); err != nil {
		return nil, fmt.Errorf("storage accounts: %w", err)
	}
	var (
		mu  sync.Mutex
		out []*Resource
	)
	err = s.forEach(ctx, len(accounts), func(i int) error {
		a := accounts[i]
		if strings.EqualFold(a.Kind, "FileStorage") { // Premium file shares only; no blob service
			return nil
		}
		var cs []azureBlobContainer
		if err := armList(ctx, c, a.ID+"/blobServices/default/containers", &cs); err != nil {
			return fmt.Errorf("storage account %s: %w", a.Name, err)
		}
		mu.Lock()
		defer mu.Unlock()
		for _, bc := range cs {
			if bc.ID == "" || bc.Name == "" || bc.Properties.Deleted {
				continue
			}
			out = append(out, s.azureBlobContainer(sub, a, bc))
		}
		return nil
	})
	return out, err
}

func (s *AzureScanner) azureBlobContainer(sub string, a azureStorageAccount, bc azureBlobContainer) *Resource {
	public := 0.0
	if bc.Properties.PublicAccess != "" && !strings.EqualFold(bc.Properties.PublicAccess, "None") {
		public = 1
	}
	m := map[string]float64{"public_access": public}
	if t := bc.Properties.LastModifiedTime; t != nil {
		m["days_since_modified"] = math.Max(0, math.Floor(s.now().Sub(*t).Hours()/24))
	}
	return azureBlob(sub, a.Location, resourceGroup(a.ID), a.Name, bc.Name, bc.ID, m).setTags(azureTags(a.Tags))
}

// azureBlob builds a blob container resource; probe is its account's id.
func azureBlob(sub, region, rg, account, container, armID string, metrics map[string]float64) *Resource {
	return &Resource{Kind: KindBlobContainer, Provider: ProviderAzure, Account: sub, Region: region, Type: "BlobContainer", ID: armID,
		Name: account + "/" + container, Metrics: metrics, displayName: rg + "/" + account + "/" + container,
		probe: strings.TrimSuffix(armID, "/blobServices/default/containers/"+container)}
}

// measureBlobAccounts sets account_blob_gib, the blob data of each storage
// account, on its containers: one Azure Monitor call per account.
func (s *AzureScanner) measureBlobAccounts(ctx context.Context, mc *armmonitor.MetricsClient, rs []*Resource) error {
	byAccount := map[string][]*Resource{}
	for _, r := range rs {
		if id, _ := r.probe.(string); id != "" {
			byAccount[id] = append(byAccount[id], r)
		}
	}
	ids := sortedKeys(byAccount)
	return s.forEach(ctx, len(ids), func(i int) error {
		st, err := s.metrics(ctx, mc, ids[i]+"/blobServices/default", "BlobCapacity", "Average")
		if err != nil {
			return fmt.Errorf("%s capacity: %w", lastSegment(ids[i]), err)
		}
		c, ok := st["BlobCapacity"]
		if !ok || c.points == 0 {
			return nil
		}
		gib := math.Round(c.maxAvg/(1<<30)*10) / 10
		for _, r := range byAccount[ids[i]] {
			r.Metrics["account_blob_gib"] = gib
		}
		return nil
	})
}

// armList GETs an ARM collection and follows nextLink.
func armList[T any](ctx context.Context, c *arm.Client, path string, out *[]T) error {
	next := runtime.JoinPaths(c.Endpoint(), path) + "?api-version=" + azureStorageAPI
	for pages := 0; next != ""; pages++ {
		if pages == 1000 {
			return errors.New("more than 1000 pages")
		}
		req, err := runtime.NewRequest(ctx, http.MethodGet, next)
		if err != nil {
			return err
		}
		resp, err := c.Pipeline().Do(req)
		if err != nil {
			return err
		}
		if !runtime.HasStatusCode(resp, http.StatusOK) {
			return runtime.NewResponseError(resp)
		}
		var page struct {
			Value    []T    `json:"value"`
			NextLink string `json:"nextLink"`
		}
		if err := runtime.UnmarshalAsJSON(resp, &page); err != nil {
			return err
		}
		*out = append(*out, page.Value...)
		next = page.NextLink
	}
	return nil
}
