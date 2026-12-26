package models

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/shopspring/decimal"
)

type Rule struct {
	ID       int64
	UserID   int64
	ChatID   int64
	Store    string
	Query    string
	Category string
	City     string
	MinPrice *decimal.Decimal
	MaxPrice *decimal.Decimal
	Enabled  bool
}

type Offer struct {
	Key         string
	Store       string
	Category    string
	Title       string
	Description string
	URL         string
	Price       decimal.Decimal
	OldPrice    *decimal.Decimal
	City        string
	Images      []string
}

type User struct {
	UserID    int64
	Username  string
	FirstName string
	ChatID    int64
}

// Category is a store category node; ParentExtCode links a child to its parent.
type Category struct {
	ID            int64
	Title         string
	ExtCode       string
	ParentExtCode string
	HasChildren   bool
}

// CategoryRef represents a persisted rule category selection.
type CategoryRef struct {
	ID       int64
	Title    string
	IsParent bool
}

// ParseCategoryRef decodes "kind:id" or "kind:id:title" category strings.
func ParseCategoryRef(raw string) (CategoryRef, bool) {
	if raw == "" {
		return CategoryRef{}, false
	}
	parts := strings.SplitN(raw, ":", 3)
	if len(parts) < 2 {
		return CategoryRef{}, false
	}
	var isParent bool
	switch parts[0] {
	case "parent":
		isParent = true
	case "child":
	default:
		return CategoryRef{}, false
	}
	id, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || id <= 0 {
		return CategoryRef{}, false
	}
	ref := CategoryRef{ID: id, IsParent: isParent}
	if len(parts) == 3 {
		ref.Title = parts[2]
	}
	return ref, true
}

// Encode serializes the reference for storage in rules.category.
func (c CategoryRef) Encode() string {
	if c.ID <= 0 {
		return ""
	}
	kind := "child"
	if c.IsParent {
		kind = "parent"
	}
	if c.Title == "" {
		return fmt.Sprintf("%s:%d", kind, c.ID)
	}
	return fmt.Sprintf("%s:%d:%s", kind, c.ID, c.Title)
}

// DisplayTitle returns the stored title or a fallback label containing the ID.
func (c CategoryRef) DisplayTitle() string {
	if c.Title != "" {
		return c.Title
	}
	if c.ID <= 0 {
		return ""
	}
	return fmt.Sprintf("категория %d", c.ID)
}
