package komissionki

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/rawizhere/gosift/internal/models"
)

// apiCategoryListItem is one node of the store category list.
type apiCategoryListItem struct {
	ID            int64  `json:"id"`
	Title         string `json:"title"`
	ExtCode       string `json:"extCode"`
	ParentExtCode string `json:"parentExtCode"`
}

type apiCategoriesResponse struct {
	Data []apiCategoryListItem `json:"data"`
}

// Categories returns the store category tree.
func (p *Parser) Categories(ctx context.Context) ([]models.Category, error) {
	p.categoryMu.Lock()
	defer p.categoryMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if time.Now().Before(p.categoriesUntil) {
		return slices.Clone(p.categories), nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.baseURL+"/api/category", nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.client.Do(ctx, req, p.Name())
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("categories api status %d", resp.StatusCode)
	}
	var out apiCategoriesResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 10<<20)).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode categories: %w", err)
	}
	hasChildren := make(map[string]bool, len(out.Data))
	for _, c := range out.Data {
		if c.ParentExtCode != "" {
			hasChildren[c.ParentExtCode] = true
		}
	}
	cat := make([]models.Category, 0, len(out.Data))
	for _, c := range out.Data {
		cat = append(cat, models.Category{
			ID:            c.ID,
			Title:         c.Title,
			ExtCode:       c.ExtCode,
			ParentExtCode: c.ParentExtCode,
			HasChildren:   hasChildren[c.ExtCode],
		})
	}
	if len(cat) > 0 {
		p.categories = slices.Clone(cat)
		p.categoriesUntil = time.Now().Add(time.Hour)
	}
	return cat, nil
}
