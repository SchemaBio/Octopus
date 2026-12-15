package retrieval

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/SchemaBio/Octopus/pkg/ai/evidence"
	"github.com/SchemaBio/Octopus/pkg/ai/ssrf"
)

const defaultNCBIBaseURL = "https://eutils.ncbi.nlm.nih.gov/entrez/eutils/"

// PubMedRetriever queries official NCBI PubMed E-utilities with SSRF protection,
// budget accounting, bounded 1-hop citation traversal in deep mode, and pluggable
// domain-specific query builders and object matchers.
type PubMedRetriever struct {
	HTTP          *http.Client
	BaseURL       string
	UserAgent     string
	MaxResults    int
	QueryBuilder  func(Query) string
	ObjectMatcher func(q Query, text string) bool
}

// NewPubMedRetriever constructs an SSRF-hardened PubMedRetriever.
func NewPubMedRetriever(allowFakeIP bool) *PubMedRetriever {
	return &PubMedRetriever{
		HTTP:       ssrf.NewNCBIRetrievalClient(allowFakeIP),
		BaseURL:    defaultNCBIBaseURL,
		UserAgent:  "SchemaBio-Octopus/0.6 (evidence retrieval)",
		MaxResults: 5,
	}
}

func (r *PubMedRetriever) Name() string   { return "pubmed" }
func (r *PubMedRetriever) IsOnline() bool { return true }

func (r *PubMedRetriever) get(ctx context.Context, path string, params url.Values) ([]byte, error) {
	if b, ok := BudgetFromContext(ctx); ok {
		if err := b.Take(ctx); err != nil {
			return nil, err
		}
	}
	base := strings.TrimRight(r.BaseURL, "/")
	if base == "" {
		base = strings.TrimRight(defaultNCBIBaseURL, "/")
	}
	client := r.HTTP
	if client == nil {
		client = ssrf.NewNCBIRetrievalClient(false)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/"+path+"?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	ua := r.UserAgent
	if ua == "" {
		ua = "SchemaBio-Octopus/0.6 (evidence retrieval)"
	}
	req.Header.Set("User-Agent", ua)
	res, err := client.Do(req)
	if err != nil {
		return nil, errors.New("official retrieval unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("official retrieval HTTP %d", res.StatusCode)
	}
	return io.ReadAll(io.LimitReader(res.Body, 8<<20))
}

// Retrieve executes targeted or deep PubMed literature lookup for q.
func (r *PubMedRetriever) Retrieve(ctx context.Context, q Query) ([]evidence.Source, error) {
	out, err := r.retrieveOnce(ctx, q)
	if err != nil || q.Mode != ModeDeep {
		return out, err
	}
	if len(out) == 0 && q.HGVS != "" && q.Gene != "" && q.Terms == "" {
		broader := q
		broader.HGVS = ""
		out, err = r.retrieveOnce(ctx, broader)
		if err != nil {
			return out, err
		}
	}
	if len(out) > 0 && out[0].PMID != "" {
		b, e := r.get(ctx, "elink.fcgi", url.Values{
			"dbfrom":   {"pubmed"},
			"db":       {"pubmed"},
			"id":       {out[0].PMID},
			"linkname": {"pubmed_pubmed_refs"},
			"retmode":  {"xml"},
		})
		if e != nil {
			return out, e
		}
		var links struct {
			IDs []string `xml:"LinkSet>LinkSetDb>Link>Id"`
		}
		if xml.Unmarshal(b, &links) != nil {
			return out, errors.New("malformed reference links")
		}
		if len(links.IDs) > 3 {
			links.IDs = links.IDs[:3]
		}
		if len(links.IDs) > 0 {
			linked := q
			linked.IDs = links.IDs
			linked.Mode = ModeTargeted
			more, e := r.retrieveOnce(ctx, linked)
			out = append(out, more...)
			if e != nil {
				return out, e
			}
		}
	}
	return out, nil
}

func (r *PubMedRetriever) buildTerm(q Query) string {
	if r.QueryBuilder != nil {
		return strings.TrimSpace(r.QueryBuilder(q))
	}
	if strings.TrimSpace(q.Terms) != "" {
		return strings.TrimSpace(q.Terms)
	}
	return strings.TrimSpace(strings.Join([]string{q.Gene, q.HGVS, q.ProteinHGVS}, " "))
}

func (r *PubMedRetriever) retrieveOnce(ctx context.Context, q Query) ([]evidence.Source, error) {
	term := r.buildTerm(q)
	if term == "" && len(q.IDs) == 0 {
		return nil, nil
	}
	maxRes := r.MaxResults
	if maxRes <= 0 {
		maxRes = 5
	}
	ids := q.IDs
	if len(ids) == 0 {
		b, err := r.get(ctx, "esearch.fcgi", url.Values{
			"db":      {"pubmed"},
			"term":    {term},
			"retmode": {"json"},
			"retmax":  {fmt.Sprintf("%d", maxRes)},
		})
		if err != nil {
			return nil, err
		}
		var search struct {
			Result struct {
				IDs []string `json:"idlist"`
			} `json:"esearchresult"`
		}
		if json.Unmarshal(b, &search) != nil {
			return nil, errors.New("malformed official search")
		}
		ids = search.Result.IDs
	}
	if len(ids) == 0 {
		return nil, nil
	}
	b, err := r.get(ctx, "efetch.fcgi", url.Values{
		"db":      {"pubmed"},
		"id":      {strings.Join(ids, ",")},
		"retmode": {"xml"},
	})
	if err != nil {
		return nil, err
	}
	var records struct {
		Articles []struct {
			Citation struct {
				PMID    string `xml:"PMID"`
				Article struct {
					Title    string `xml:"ArticleTitle"`
					Abstract struct {
						Text []string `xml:"AbstractText"`
					} `xml:"Abstract"`
				} `xml:"Article"`
			} `xml:"MedlineCitation"`
			Data struct {
				IDs []struct {
					Type  string `xml:"IdType,attr"`
					Value string `xml:",chardata"`
				} `xml:"ArticleIdList>ArticleId"`
			} `xml:"PubmedData"`
		} `xml:"PubmedArticle"`
	}
	if xml.Unmarshal(b, &records) != nil {
		return nil, errors.New("malformed PubMed record")
	}
	var genePattern *regexp.Regexp
	if q.Gene != "" {
		genePattern = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9])` + regexp.QuoteMeta(q.Gene) + `([^A-Za-z0-9]|$)`)
	}
	out := make([]evidence.Source, 0, len(records.Articles))
	for _, a := range records.Articles {
		c := a.Citation
		abstract := strings.Join(c.Article.Abstract.Text, " ")
		content := c.Article.Title + " " + abstract
		if genePattern != nil && !genePattern.MatchString(content) {
			continue
		}
		src := evidence.Source{
			ID:               "PMID-" + c.PMID,
			Type:             evidence.SourceTypePubMed,
			PMID:             c.PMID,
			Title:            c.Article.Title,
			Snippet:          abstract,
			URL:              "https://pubmed.ncbi.nlm.nih.gov/" + c.PMID + "/",
			IdentifierValid:  true,
			RecordExists:     true,
			RetrievedAt:      time.Now().UTC().Format(time.RFC3339),
			ValidationStatus: evidence.ValidationUnverified,
		}
		if r.ObjectMatcher != nil {
			src.ObjectMatched = r.ObjectMatcher(q, content)
		}
		for _, id := range a.Data.IDs {
			if id.Type == "doi" {
				src.DOI = id.Value
			}
			if id.Type == "pmc" && strings.TrimSpace(id.Value) != "" {
				src.FullTextAvailable = true
			}
		}
		out = append(out, src)
	}
	return out, nil
}
