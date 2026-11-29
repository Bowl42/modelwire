package livetest

import (
	"fmt"
	"sort"
	"strings"

	"github.com/Bowl42/modelwire/auth"
	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/upstream"
)

// Switches that turn the suite on: nothing is sent unless Live is "1"; image and video requests, which
// cost more, also need Media "1".
const (
	EnvLive  = "AW_LIVE"
	EnvMedia = "AW_LIVE_MEDIA"
)

// AWS credentials for the aws_sigv4 auth kind (Amazon Bedrock), shared by every site that signs so,
// and the S3 location asynchronous Bedrock video jobs write to.
const (
	EnvAWSAccessKeyID     = "AW_AWS_ACCESS_KEY_ID"
	EnvAWSSecretAccessKey = "AW_AWS_SECRET_ACCESS_KEY"
	EnvAWSSessionToken    = "AW_AWS_SESSION_TOKEN"
	EnvAWSS3Output        = "AW_AWS_S3_OUTPUT_URI"
)

// EnvCapture is a directory outside the repository the suite writes raw captures to (Captures): the
// answers of documented request fields no codec reads yet. Unset: they are not sent.
const EnvCapture = "AW_LIVE_CAPTURE_DIR"

// EnvImageURL is a publicly reachable image (any size the models take, 1024x1024 works widely) sent where
// a request needs an input image and the catalog says the model takes images only by URL.
const EnvImageURL = "AW_LIVE_IMAGE_URL"

// Getenv reads an environment variable; os.Getenv in the live suite, a map in tests.
type Getenv func(string) string

// envWord turns a catalog key into an environment variable word: upper case, every character outside
// A-Z 0-9 an underscore.
func envWord(s string) string {
	b := []byte(strings.ToUpper(s))
	for i, c := range b {
		if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			b[i] = '_'
		}
	}
	return string(b)
}

// Prefix is the start of every variable of a site: AW_<PROVIDER>, and _<SITE> where the provider has
// more than one site (AW_OPENAI, AW_MOONSHOT_CN, AW_ALIBABA_INTL).
func Prefix(p *catalog.Provider, s *catalog.Site) string {
	out := "AW_" + envWord(p.Key)
	if len(p.Sites) > 1 {
		out += "_" + envWord(s.Key)
	}
	return out
}

// KeyVar is the API key of a site, for the bearer, header and query auth kinds: <prefix>_API_KEY.
func KeyVar(p *catalog.Provider, s *catalog.Site) string { return Prefix(p, s) + "_API_KEY" }

// EndpointKeyVar is a key for one endpoint only, taken over KeyVar where set: a plan's key on a coding or
// token plan endpoint (<prefix>_<ENDPOINT>_API_KEY).
func EndpointKeyVar(p *catalog.Provider, s *catalog.Site, e catalog.Endpoint) string {
	return Prefix(p, s) + "_" + envWord(e.Key) + "_API_KEY"
}

// RegionVar selects the region of a site the run sends to: <prefix>_REGION. Unset: the site's first
// region. Endpoints that do not serve it are skipped, so one run covers one region of a site.
func RegionVar(p *catalog.Provider, s *catalog.Site) string { return Prefix(p, s) + "_REGION" }

// ScopeVar names the deployment scope of the site's account the run sends from (<prefix>_SCOPE), for
// sites with scopes. Unset: each model is viewed in the scope of the run region its listing names.
func ScopeVar(p *catalog.Provider, s *catalog.Site) string { return Prefix(p, s) + "_SCOPE" }

// ModelVar picks the model a site's targets send (<prefix>_MODEL), and EndpointModelVar the model of one
// endpoint's targets (<prefix>_<ENDPOINT>_MODEL), taken over ModelVar: a request id
// or a catalog model id. A target sends it where it is one of the target's candidates, else the cheapest.
func ModelVar(p *catalog.Provider, s *catalog.Site) string { return Prefix(p, s) + "_MODEL" }

// EndpointModelVar is ModelVar for one endpoint.
func EndpointModelVar(p *catalog.Provider, s *catalog.Site, e catalog.Endpoint) string {
	return Prefix(p, s) + "_" + envWord(e.Key) + "_MODEL"
}

// VariableVar holds an endpoint variable of the caller's account ({workspace_id}): <prefix>_<NAME>.
func VariableVar(p *catalog.Provider, s *catalog.Site, name string) string {
	return Prefix(p, s) + "_" + envWord(name)
}

// SiteRegion is the region a run sends a site's requests to: the region variable, else the site's first
// region, else none.
func SiteRegion(p *catalog.Provider, s *catalog.Site, env Getenv) string {
	if r := env(RegionVar(p, s)); r != "" {
		return r
	}
	if len(s.Regions) > 0 {
		return s.Regions[0]
	}
	return ""
}

// Access is how a target's requests are sent: where, and with which credentials.
type Access struct {
	BaseURL string
	Auth    auth.Signer
	// Secrets are the credential values and the account's endpoint variables, for redacting samples.
	Secrets []string
	// Kind is the catalog auth kind used.
	Kind string
}

// Resolve finds a target's base URL (the catalog endpoint's, its region and variables filled in) and the
// credentials of the first auth kind of the endpoint whose variables are set. missing names the variables
// that would make the target runnable when none is; err is for what no variable can fix.
func Resolve(t Target, env Getenv) (a Access, missing []string, err error) {
	p, s, e := t.Provider, t.Site, t.Endpoint
	vars := map[string]string{}
	for _, v := range e.Variables {
		name := VariableVar(p, s, v.Name)
		if x := env(name); x != "" {
			vars[v.Name] = x
		} else {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return Access{}, missing, nil
	}
	if a.BaseURL, err = e.URL(t.Region, vars); err != nil {
		return Access{}, nil, err
	}
	var accountValues []string
	for _, x := range vars {
		accountValues = append(accountValues, x)
	}
	var kinds []string
	for _, au := range s.AuthFor(e, t.Dialect) {
		if au.DeploymentIDsOnly {
			continue
		}
		kinds = append(kinds, au.Kind)
		switch au.Kind {
		case "bearer", "header", "query":
			key, from := "", []string{EndpointKeyVar(p, s, e), KeyVar(p, s)}
			for _, v := range from {
				if key = env(v); key != "" {
					break
				}
			}
			if key == "" {
				missing = append(missing, from...)
				continue
			}
			a.Secrets, a.Kind = append([]string{key}, accountValues...), au.Kind
			if a.Auth, err = upstream.NewSigner(au, t.Region, upstream.Credential{Key: key}); err != nil {
				return Access{}, nil, err
			}
			return a, nil, nil
		case "aws_sigv4":
			id, secret := env(EnvAWSAccessKeyID), env(EnvAWSSecretAccessKey)
			if id == "" || secret == "" {
				missing = append(missing, EnvAWSAccessKeyID, EnvAWSSecretAccessKey)
				continue
			}
			token := env(EnvAWSSessionToken)
			a.Secrets, a.Kind = append([]string{id, secret, token}, accountValues...), au.Kind
			if a.Auth, err = upstream.NewSigner(au, t.Region, upstream.Credential{Key: id, Secret: secret, SessionToken: token}); err != nil {
				return Access{}, nil, err
			}
			return a, nil, nil
		}
	}
	if len(missing) == 0 {
		return Access{}, nil, fmt.Errorf("no auth kind the suite can send (%s)", strings.Join(kinds, ", "))
	}
	return Access{}, dedupe(missing), nil
}

func dedupe(l []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range l {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

// Vars lists the variables the suite reads for a catalog's sites, sorted: the switches, the image URL and
// capture directory, each site's key,
// model, region, scope and endpoint variables, the endpoint keys of endpoints a site plan names, and the
// AWS variables where a site signs with aws_sigv4. Every endpoint also takes EndpointKeyVar and
// EndpointModelVar; keys are listed only where a plan names the endpoint, endpoint models never.
func Vars(c *catalog.Catalog) []string {
	set := map[string]bool{EnvLive: true, EnvMedia: true, EnvImageURL: true, EnvCapture: true}
	for _, p := range c.Providers {
		for i := range p.Sites {
			s := &p.Sites[i]
			planned := map[string]bool{}
			for _, pl := range s.Plans {
				for _, e := range pl.Endpoints {
					planned[e] = true
				}
			}
			set[ModelVar(p, s)] = true
			if len(s.Regions) > 0 {
				set[RegionVar(p, s)] = true
			}
			if len(s.Scopes) > 0 {
				set[ScopeVar(p, s)] = true
			}
			for _, e := range s.Endpoints {
				for _, v := range e.Variables {
					set[VariableVar(p, s, v.Name)] = true
				}
				if planned[e.Key] {
					set[EndpointKeyVar(p, s, e)] = true
				}
				var auths []catalog.Auth
				for _, d := range e.Dialects {
					auths = append(auths, s.AuthFor(e, d)...)
				}
				for _, au := range auths {
					switch au.Kind {
					case "bearer", "header", "query":
						set[KeyVar(p, s)] = true
					case "aws_sigv4":
						set[EnvAWSAccessKeyID], set[EnvAWSSecretAccessKey], set[EnvAWSSessionToken] = true, true, true
						set[EnvAWSS3Output] = true
					}
				}
			}
		}
	}
	out := make([]string, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// PickModel is the candidate a target sends: the one EndpointModelVar, else ModelVar, names (by request
// id or catalog model id) where it is a candidate, else the first. note says why a named model was not
// taken ("" when none was named or it was). The endpoint's variable is tried before the site's.
func PickModel(t Target, cands []Candidate, env Getenv) (c Candidate, note string) {
	var missed []string
	for _, v := range []string{EndpointModelVar(t.Provider, t.Site, t.Endpoint), ModelVar(t.Provider, t.Site)} {
		if env(v) == "" {
			continue
		}
		want := env(v)
		for _, x := range cands {
			if x.ID == want || x.Model.ID == want {
				return x, ""
			}
		}
		missed = append(missed, v+"="+want)
	}
	if len(missed) > 0 {
		note = strings.Join(missed, ", ") + " not a candidate here; sending the cheapest"
	}
	return cands[0], note
}
