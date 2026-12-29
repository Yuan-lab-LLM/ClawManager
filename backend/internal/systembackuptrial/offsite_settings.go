package systembackuptrial

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
)

const offsiteOwner = "clawmanager.io/trial-offsite"

var offsiteRegion = regexp.MustCompile("^[a-z0-9][a-z0-9-]{0,62}$")

func validOffsiteEndpoint(value string) bool {
	host := value
	if strings.Contains(value, ":") {
		h, port, err := net.SplitHostPort(value)
		n, e := strconv.Atoi(port)
		if err != nil || e != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return false
		}
		host = h
	}
	return len(validation.IsDNS1123Subdomain(host)) == 0
}

type offsiteSecrets interface {
	Get(context.Context, string, meta.GetOptions) (*core.Secret, error)
	Patch(context.Context, string, types.PatchType, []byte, meta.PatchOptions, ...string) (*core.Secret, error)
}

func managedSecrets(ns string) (offsiteSecrets, error) {
	config, err := inClusterEnvironmentConfig(ns)
	if err != nil {
		return nil, err
	}
	client, err := coreclient.NewForConfig(config)
	if err != nil {
		return nil, err
	}
	return client.Secrets(ns), nil
}

type storageSettings struct {
	config  offsiteConfig
	secret  *core.Secret
	secrets offsiteSecrets
}

func (s *Service) loadOffsite(ctx context.Context, p trialEnvironment) (storageSettings, error) {
	var st storageSettings
	v := p.Source
	if s.recoveryConfigured(p) {
		v = p.Target
		v.OffsiteEndpoint = s.value("RECOVERY_ENDPOINT")
		v.OffsiteSecret = s.value("RECOVERY_SECRET")
	} else if p.Side != "source" || v.OffsiteSecret == "" || s.value("RUNTIME_BACKUP_ID") != "" {
		return st, errConfig
	}
	if v.OffsiteEndpoint == "" {
		raw, err := readSetting(s.value("OFFSITE_CONFIG_FILE"), 16<<10)
		if err != nil {
			return st, errConfig
		}
		defer clear(raw)
		if !decodeDeliveryJSON(raw, &st.config) {
			return st, errConfig
		}
		return st, nil
	}
	open := s.offsiteSecrets
	if open == nil {
		open = managedSecrets
	}
	client, err := open(v.Namespace)
	if err != nil {
		return st, errConfig
	}
	secret, err := client.Get(ctx, v.OffsiteSecret, meta.GetOptions{})
	if err != nil || secret.Namespace != v.Namespace || secret.Name != v.OffsiteSecret || secret.Type != core.SecretTypeOpaque ||
		secret.UID == "" || secret.ResourceVersion == "" || secret.DeletionTimestamp != nil || secret.Annotations[offsiteOwner] != v.Namespace ||
		len(secret.Data) != 1 {
		return st, errConfig
	}
	st.secret, st.secrets = secret, client
	raw := secret.Data["config.json"]
	if string(raw) == `{"enabled":false}` {
		st.config.Endpoint = v.OffsiteEndpoint
		return st, nil
	}
	if len(raw) > 16<<10 || !decodeDeliveryJSON(raw, &st.config) || st.config.Endpoint != v.OffsiteEndpoint || st.config.Bucket == "" {
		return storageSettings{}, errConfig
	}
	return st, nil
}

func (s *Service) configuredOffsite(ctx context.Context, p trialEnvironment, transport http.RoundTripper) (offsiteStore, error) {
	st, err := s.loadOffsite(ctx, p)
	if err != nil {
		return offsiteStore{}, err
	}
	if st.secret != nil && st.config.Bucket == "" {
		return offsiteStore{}, nil
	}
	return st.config.store(transport)
}

type offsiteView struct {
	Endpoint string `json:"endpoint"`
	Bucket   string `json:"bucket"`
	Region   string `json:"region"`
	Revision string `json:"revision,omitempty"`
	Managed  bool   `json:"managed"`
	Enabled  bool   `json:"enabled"`
	Verified bool   `json:"verified"`
}

func (st storageSettings) view() offsiteView {
	v := offsiteView{Endpoint: st.config.Endpoint, Region: st.config.Region, Bucket: st.config.Bucket, Enabled: st.config.Bucket != "", Managed: st.secret != nil}
	if st.secret != nil {
		v.Revision = st.secret.ResourceVersion
	}
	return v
}

type offsiteInput struct {
	Revision  string `json:"revision"`
	Bucket    string `json:"bucket"`
	Region    string `json:"region"`
	AccessKey string `json:"access_key"`
	SecretKey string `json:"secret_key"`
}

func (st storageSettings) candidate(in offsiteInput, save bool) (offsiteConfig, bool) {
	cfg := st.config
	if in == (offsiteInput{}) && !save && cfg.Bucket != "" {
		return cfg, true
	}
	if st.secret == nil || in.Revision != st.secret.ResourceVersion || in.Bucket == "" || !offsiteRegion.MatchString(in.Region) ||
		in.AccessKey == "" || in.SecretKey == "" || strings.ContainsAny(in.AccessKey+in.SecretKey, "\r\n\x00") ||
		(cfg.Bucket != "" && (cfg.Bucket != in.Bucket || cfg.Region != in.Region)) {
		return offsiteConfig{}, false
	}
	cfg.Bucket, cfg.Region, cfg.AccessKey, cfg.SecretKey = in.Bucket, in.Region, in.AccessKey, in.SecretKey
	return cfg, true
}

// Verify the same permissions as a real copy, using a fixed key and a random
// non-business payload. The backup account never needs DeleteObject.
func (store offsiteStore) probe(ctx context.Context, p trialEnvironment) string {
	versions, err := store.client.GetBucketVersioning(ctx, store.bucket)
	if err != nil {
		return "connection"
	}
	if !versions.Enabled() {
		return "versioning"
	}
	payload := []byte("CM backup storage test " + newID())
	var receipt offsiteCopy
	err = store.upload(ctx, "clawmanager/"+profilePlacementID(p)+"/connection-test.txt", int64(len(payload)), func(dst io.Writer) error {
		_, err := io.Copy(dst, bytes.NewReader(payload))
		return err
	}, &receipt)
	if err != nil {
		return "readback"
	}
	return ""
}

func (s *Service) offsiteSettings(c *gin.Context) { s.manageOffsite(c, nil) }

func (s *Service) manageOffsite(c *gin.Context, transport http.RoundTripper) {
	c.Header("Cache-Control", "no-store")
	p, err := s.environmentProfile()
	if err != nil || s.value("RUNTIME_BACKUP_ID") != "" || !s.recoveryConfigured(p) && (p.Side != "source" || p.Source.OffsiteSecret == "") {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	if c.Request.URL.RawQuery != "" {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 25*time.Second)
	defer cancel()
	st, err := s.loadOffsite(ctx, p)
	if err != nil {
		c.JSON(503, gin.H{"code": "configuration"})
		return
	}
	if c.Request.Method == http.MethodGet {
		if st.secret == nil || st.config.Bucket != "" {
			if _, err := st.config.store(transport); err != nil {
				c.JSON(503, gin.H{"code": "configuration"})
				return
			}
		}
		c.JSON(200, st.view())
		return
	}
	save := c.Request.Method == http.MethodPut
	var in offsiteInput
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 8192))
	defer clear(raw)
	if err != nil || c.ContentType() != "application/json" || !decodeDeliveryJSON(raw, &in) {
		c.AbortWithStatus(400)
		return
	}
	if save && st.secret == nil {
		c.AbortWithStatus(403)
		return
	}
	if st.secret != nil && (save || in.Revision != "") && in.Revision != st.secret.ResourceVersion {
		c.JSON(409, gin.H{"code": "stale"})
		return
	}
	cfg, ok := st.candidate(in, save)
	if !ok {
		c.JSON(400, gin.H{"code": "invalid"})
		return
	}
	store, err := cfg.store(transport)
	if err != nil {
		c.JSON(400, gin.H{"code": "invalid"})
		return
	}
	var problem string
	if p.Side == "target" {
		problem = store.probeRecovery(ctx, p)
	} else {
		problem = store.probe(ctx, p)
	}
	if problem != "" {
		c.JSON(422, gin.H{"code": problem})
		return
	}
	if save {
		content, _ := json.Marshal(cfg)
		defer clear(content)
		if len(content) > 16<<10 {
			c.AbortWithStatus(400)
			return
		}
		patch, _ := json.Marshal([]gin.H{
			{"op": "test", "path": "/metadata/uid", "value": st.secret.UID},
			{"op": "test", "path": "/metadata/resourceVersion", "value": st.secret.ResourceVersion},
			{"op": "replace", "path": "/data/config.json", "value": content},
		})
		defer clear(patch)
		updated, err := st.secrets.Patch(ctx, st.secret.Name, types.JSONPatchType, patch, meta.PatchOptions{})
		if err != nil || updated.UID != st.secret.UID || !bytes.Equal(updated.Data["config.json"], content) {
			c.JSON(409, gin.H{"code": "stale"})
			return
		}
		st.secret, st.config = updated, cfg
	}
	view := st.view()
	view.Verified = true
	c.JSON(200, view)
}
