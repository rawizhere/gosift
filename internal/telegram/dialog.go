package telegram

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/mymmrac/telego"
	te "github.com/mymmrac/telego/telegoutil"
	"github.com/shopspring/decimal"

	"github.com/rawizhere/gosift/internal/models"
)

type dialogData struct {
	RuleID     int64  `json:"rule_id,omitempty"`
	Store      string `json:"store,omitempty"`
	Query      string `json:"query,omitempty"`
	Category   string `json:"category,omitempty"`
	CategoryID int64  `json:"category_id,omitempty"`
	IsParent   bool   `json:"is_parent,omitempty"`
	City       string `json:"city,omitempty"`
	MinPrice   string `json:"min_price,omitempty"`
	MaxPrice   string `json:"max_price,omitempty"`
	Field      string `json:"field,omitempty"`
}

func (b *Bot) cmdAdd(ctx context.Context, msg *telego.Message) {
	b.startAdd(ctx, msg.Chat.ID, msg.From.ID)
}

func (b *Bot) startAdd(ctx context.Context, chatID, userID int64) {
	if len(b.stores) == 0 {
		b.send(ctx, chatID, "Магазины недоступны.")
		return
	}
	b.setDialog(ctx, chatID, userID, "add.store", dialogData{})
	b.askStore(ctx, chatID)
}

func (b *Bot) cmdEdit(ctx context.Context, msg *telego.Message) {
	b.startEdit(ctx, msg.Chat.ID, msg.From.ID)
}

func (b *Bot) startEdit(ctx context.Context, chatID, userID int64) {
	rules, err := b.repo.ListRulesByUserInChat(ctx, userID, chatID)
	if err != nil {
		b.log.Error("list rules", "user", userID, "chat", chatID, "error", err)
		b.send(ctx, chatID, "Ошибка при чтении правил.")
		return
	}
	if len(rules) == 0 {
		b.send(ctx, chatID, "Правил нет. Добавь через /add.")
		return
	}
	b.setDialog(ctx, chatID, userID, "edit.choose", dialogData{})
	b.askRule(ctx, chatID, rules)
}

func (b *Bot) handleDialogStep(ctx context.Context, msg *telego.Message, text string) {
	chatID, userID := msg.Chat.ID, msg.From.ID
	state, raw, err := b.repo.GetDialogState(ctx, chatID, userID)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			b.log.Error("get dialog state", "chat", chatID, "user", userID, "error", err)
		}
		return
	}
	d := b.unmarshalDialog(chatID, raw)

	switch state {
	case "add.query":
		d.Query = text
		b.setDialog(ctx, chatID, userID, "add.city", d)
		b.askCity(ctx, chatID)
	case "add.city":
		d.City = parseCity(text)
		b.setDialog(ctx, chatID, userID, "add.min_price", d)
		b.askPrice(ctx, chatID, "Мин. цена (0 — без min):")
	case "add.min_price":
		if !validPrice(text) {
			b.send(ctx, chatID, "Введи неотрицательное число, например 10000.")
			return
		}
		d.MinPrice = normalizePrice(text)
		b.setDialog(ctx, chatID, userID, "add.max_price", d)
		b.askPrice(ctx, chatID, "Макс. цена (0 — без max):")
	case "add.max_price":
		if !validPrice(text) {
			b.send(ctx, chatID, "Введи неотрицательное число, например 50000.")
			return
		}
		maxPrice := normalizePrice(text)
		if !validPriceBounds(parseDec(d.MinPrice), parseDec(maxPrice)) {
			b.send(ctx, chatID, "Макс. цена не может быть меньше мин. цены.")
			return
		}
		d.MaxPrice = maxPrice
		b.setDialog(ctx, chatID, userID, "add.confirm", d)
		b.askConfirm(ctx, chatID, d)
	case "edit.value":
		if !validFieldValue(d.Field, text) {
			b.send(ctx, chatID, "Некорректное значение.")
			return
		}
		b.saveEdit(ctx, msg, d, text)
	default:
		b.send(ctx, chatID, "Не понял. Используй команды или /help.")
	}
}

func (b *Bot) handleCallback(ctx context.Context, cb *telego.CallbackQuery) {
	if cb == nil || cb.Message == nil {
		return
	}
	userID := cb.From.ID
	if !b.allowedUser(userID) {
		return
	}
	if err := b.bot.AnswerCallbackQuery(ctx, &telego.AnswerCallbackQueryParams{CallbackQueryID: cb.ID}); err != nil {
		b.log.Warn("answer callback query", "error", err)
	}
	chatID := cb.Message.GetChat().ID
	// No active dialog is normal for menu callbacks, each branch checks the state itself.
	state, raw, err := b.repo.GetDialogState(ctx, chatID, userID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		b.log.Error("get dialog state", "chat", chatID, "user", userID, "error", err)
		return
	}
	d := b.unmarshalDialog(chatID, raw)

	parts := strings.Split(cb.Data, ":")
	switch parts[0] {
	case "menu":
		if len(parts) < 2 {
			return
		}
		b.handleMenu(ctx, cb, chatID, parts[1])
	case "store":
		if len(parts) < 2 || state != "add.store" {
			return
		}
		d.Store = parts[1]
		d.Category = ""
		d.CategoryID = 0
		d.IsParent = false
		b.setDialog(ctx, chatID, userID, "add.category", d)
		b.askCategory(ctx, chatID, userID, "add.category", d, nil)
	case "category":
		b.handleCategoryPick(ctx, cb, chatID, parts, state, d)
	case "query":
		if len(parts) < 2 || state != "add.query" || parts[1] != "all" {
			return
		}
		d.Query = ""
		b.setDialog(ctx, chatID, userID, "add.city", d)
		b.askCity(ctx, chatID)
	case "city":
		if len(parts) < 2 || state != "add.city" {
			return
		}
		if parts[1] == "moskva" {
			d.City = "Москва"
		} else {
			d.City = ""
		}
		b.setDialog(ctx, chatID, userID, "add.min_price", d)
		b.askPrice(ctx, chatID, "Мин. цена (0 — без min):")
	case "confirm":
		if len(parts) < 2 {
			return
		}
		if parts[1] == "yes" {
			if state == "add.confirm" {
				b.createRule(ctx, cb, chatID, d)
			}
		} else {
			b.clearDialog(ctx, chatID, userID)
			b.send(ctx, chatID, "Отменено.")
		}
	case "edit":
		b.editField(ctx, cb, chatID, parts, state, d)
	case "back":
		b.goBack(ctx, cb, chatID, state, d)
	}
}

func (b *Bot) editField(ctx context.Context, cb *telego.CallbackQuery, chatID int64, parts []string, state string, d dialogData) {
	if len(parts) < 3 {
		return
	}
	userID := cb.From.ID
	switch parts[1] {
	case "rule":
		ruleID := parseID(parts[2])
		if ruleID == 0 {
			return
		}
		rule, err := b.repo.GetRule(ctx, ruleID, userID)
		if err != nil {
			b.send(ctx, chatID, "Правило не найдено.")
			return
		}
		d.RuleID = ruleID
		d.Store = rule.Store
		b.setDialog(ctx, chatID, userID, "edit.field", d)
		b.askField(ctx, chatID)
	case "field":
		if state != "edit.field" {
			return
		}
		d.Field = parts[2]
		if d.Field == "category" {
			d.Category = ""
			d.CategoryID = 0
			d.IsParent = false
			b.setDialog(ctx, chatID, userID, "edit.category", d)
			b.askCategory(ctx, chatID, userID, "edit.category", d, nil)
			return
		}
		b.setDialog(ctx, chatID, userID, "edit.value", d)
		b.send(ctx, chatID, fieldPrompt(d.Field))
	}
}

func (b *Bot) goBack(ctx context.Context, cb *telego.CallbackQuery, chatID int64, state string, d dialogData) {
	userID := cb.From.ID
	switch state {
	case "add.category", "edit.category":
		if d.CategoryID != 0 && d.IsParent {
			d.Category = ""
			d.CategoryID = 0
			d.IsParent = false
			b.setDialog(ctx, chatID, userID, state, d)
			b.askCategory(ctx, chatID, userID, state, d, nil)
			return
		}
		if state == "edit.category" {
			b.setDialog(ctx, chatID, userID, "edit.field", d)
			b.askField(ctx, chatID)
			return
		}
		b.setDialog(ctx, chatID, userID, "add.store", d)
		b.askStore(ctx, chatID)
	case "add.query":
		d.Category = ""
		d.CategoryID = 0
		d.IsParent = false
		b.setDialog(ctx, chatID, userID, "add.category", d)
		b.askCategory(ctx, chatID, userID, "add.category", d, nil)
	case "add.city":
		b.setDialog(ctx, chatID, userID, "add.query", d)
		b.askQuery(ctx, chatID, d)
	case "add.min_price":
		b.setDialog(ctx, chatID, userID, "add.city", d)
		b.askCity(ctx, chatID)
	case "add.max_price":
		b.setDialog(ctx, chatID, userID, "add.min_price", d)
		b.askPrice(ctx, chatID, "Мин. цена (0 — без min):")
	case "add.confirm":
		b.setDialog(ctx, chatID, userID, "add.max_price", d)
		b.askPrice(ctx, chatID, "Макс. цена (0 — без max):")
	case "edit.field":
		rules, err := b.repo.ListRulesByUserInChat(ctx, userID, chatID)
		if err == nil {
			b.setDialog(ctx, chatID, userID, "edit.choose", d)
			b.askRule(ctx, chatID, rules)
		}
	}
}

func (b *Bot) createRule(ctx context.Context, cb *telego.CallbackQuery, chatID int64, d dialogData) {
	userID := cb.From.ID
	if d.Store == "" {
		b.clearDialog(ctx, chatID, userID)
		b.send(ctx, chatID, "Некорректные данные правила. Начни заново через /add.")
		return
	}
	minPrice, ok := parseOptionalPrice(d.MinPrice)
	if !ok {
		b.clearDialog(ctx, chatID, userID)
		b.send(ctx, chatID, "Некорректная мин. цена. Начни заново через /add.")
		return
	}
	maxPrice, ok := parseOptionalPrice(d.MaxPrice)
	if !ok || !validPriceBounds(minPrice, maxPrice) {
		b.clearDialog(ctx, chatID, userID)
		b.send(ctx, chatID, "Некорректный диапазон цен. Начни заново через /add.")
		return
	}
	cat := models.CategoryRef{ID: d.CategoryID, Title: d.Category, IsParent: d.IsParent}.Encode()
	rule := models.Rule{
		UserID:   userID,
		ChatID:   chatID,
		Store:    d.Store,
		Query:    d.Query,
		Category: cat,
		City:     d.City,
		MinPrice: minPrice,
		MaxPrice: maxPrice,
		Enabled:  true,
	}
	if err := b.repo.CreateRule(ctx, rule); err != nil {
		b.log.Error("create rule", "error", err)
		b.send(ctx, chatID, "Ошибка при сохранении.")
		return
	}
	b.clearDialog(ctx, chatID, userID)
	b.send(ctx, chatID, "Правило добавлено: "+d.Query)
}

func (b *Bot) saveEdit(ctx context.Context, msg *telego.Message, d dialogData, value string) {
	chatID, userID := msg.Chat.ID, msg.From.ID
	rule, err := b.repo.GetRule(ctx, d.RuleID, userID)
	if err != nil {
		b.send(ctx, chatID, "Правило не найдено.")
		b.clearDialog(ctx, chatID, userID)
		return
	}
	switch d.Field {
	case "query":
		rule.Query = value
	case "city":
		rule.City = parseCity(value)
	case "min_price":
		minPrice := parseDec(normalizePrice(value))
		if !validPriceBounds(minPrice, rule.MaxPrice) {
			b.send(ctx, chatID, "Мин. цена не может быть больше макс. цены.")
			return
		}
		rule.MinPrice = minPrice
	case "max_price":
		maxPrice := parseDec(normalizePrice(value))
		if !validPriceBounds(rule.MinPrice, maxPrice) {
			b.send(ctx, chatID, "Макс. цена не может быть меньше мин. цены.")
			return
		}
		rule.MaxPrice = maxPrice
	default:
		b.clearDialog(ctx, chatID, userID)
		b.send(ctx, chatID, "Неизвестное поле.")
		return
	}
	if err := b.repo.UpdateRule(ctx, rule); err != nil {
		b.log.Error("update rule", "error", err)
		b.send(ctx, chatID, "Ошибка при сохранении.")
		return
	}
	b.clearDialog(ctx, chatID, userID)
	b.send(ctx, chatID, "Правило обновлено.")
}

func (b *Bot) askStore(ctx context.Context, chatID int64) {
	rows := make([][]telego.InlineKeyboardButton, 0, len(b.stores))
	for _, s := range b.stores {
		rows = append(rows, te.InlineKeyboardRow(telego.InlineKeyboardButton{Text: s, CallbackData: "store:" + s}))
	}
	b.sendMarkup(ctx, chatID, "Какой магазин?", te.InlineKeyboard(rows...))
}

func backRow() []telego.InlineKeyboardButton {
	return te.InlineKeyboardRow(telego.InlineKeyboardButton{Text: "Назад", CallbackData: "back"})
}

func (b *Bot) askQuery(ctx context.Context, chatID int64, d dialogData) {
	if d.Category != "" {
		text := fmt.Sprintf("Магазин: %s\nКатегория: %s\nЧто ищем?", d.Store, d.Category)
		b.sendMarkup(ctx, chatID, text, te.InlineKeyboard(
			te.InlineKeyboardRow(telego.InlineKeyboardButton{Text: "Все товары (пропустить)", CallbackData: "query:all"}),
			backRow(),
		))
		return
	}
	b.sendMarkup(ctx, chatID, "Магазин: "+d.Store+"\nЧто ищем?", te.InlineKeyboard(backRow()))
}

func (b *Bot) askCity(ctx context.Context, chatID int64) {
	b.sendMarkup(ctx, chatID, "Город? (по умолчанию Москва, введи 0 для всех городов)", te.InlineKeyboard(
		te.InlineKeyboardRow(
			telego.InlineKeyboardButton{Text: "Москва", CallbackData: "city:moskva"},
			telego.InlineKeyboardButton{Text: "Все города", CallbackData: "city:all"},
		),
		backRow(),
	))
}

func (b *Bot) askPrice(ctx context.Context, chatID int64, prompt string) {
	b.sendMarkup(ctx, chatID, prompt, te.InlineKeyboard(backRow()))
}

func (b *Bot) askConfirm(ctx context.Context, chatID int64, d dialogData) {
	line := fmt.Sprintf("Правило:\nМагазин: %s\nТовар: %s\nГород: %s\nЦена: %s — %s",
		d.Store, d.Query, d.City, orDash(d.MinPrice), orDash(d.MaxPrice))
	if d.Category != "" {
		line += fmt.Sprintf("\nКатегория: %s", d.Category)
	}
	b.sendMarkup(ctx, chatID, line, te.InlineKeyboard(
		te.InlineKeyboardRow(
			telego.InlineKeyboardButton{Text: "Да", CallbackData: "confirm:yes"},
			telego.InlineKeyboardButton{Text: "Отмена", CallbackData: "confirm:no"},
		),
		backRow(),
	))
}

func (b *Bot) askRule(ctx context.Context, chatID int64, rules []models.Rule) {
	rows := make([][]telego.InlineKeyboardButton, 0, len(rules))
	for _, r := range rules {
		label := fmt.Sprintf("%d. %s", r.ID, r.Query)
		rows = append(rows, te.InlineKeyboardRow(telego.InlineKeyboardButton{Text: label, CallbackData: fmt.Sprintf("edit:rule:%d", r.ID)}))
	}
	b.sendMarkup(ctx, chatID, "Какое правило изменить?", te.InlineKeyboard(rows...))
}

func (b *Bot) askField(ctx context.Context, chatID int64) {
	b.sendMarkup(ctx, chatID, "Что изменить?", te.InlineKeyboard(
		te.InlineKeyboardRow(telego.InlineKeyboardButton{Text: "Товар", CallbackData: "edit:field:query"}),
		te.InlineKeyboardRow(telego.InlineKeyboardButton{Text: "Категория", CallbackData: "edit:field:category"}),
		te.InlineKeyboardRow(telego.InlineKeyboardButton{Text: "Город", CallbackData: "edit:field:city"}),
		te.InlineKeyboardRow(telego.InlineKeyboardButton{Text: "Мин. цена", CallbackData: "edit:field:min_price"}),
		te.InlineKeyboardRow(telego.InlineKeyboardButton{Text: "Макс. цена", CallbackData: "edit:field:max_price"}),
		backRow(),
	))
}

func (b *Bot) sendMarkup(ctx context.Context, chatID int64, text string, markup telego.ReplyMarkup) {
	if _, err := b.bot.SendMessage(ctx, &telego.SendMessageParams{
		ChatID:      telego.ChatID{ID: chatID},
		Text:        text,
		ReplyMarkup: markup,
	}); err != nil {
		b.log.Warn("send markup message", "chat", chatID, "error", err)
	}
}

func (b *Bot) unmarshalDialog(chatID int64, raw string) dialogData {
	d := dialogData{}
	if raw == "" {
		return d
	}
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		b.log.Warn("unmarshal dialog data", "chat", chatID, "error", err)
	}
	return d
}

func (b *Bot) setDialog(ctx context.Context, chatID, userID int64, state string, d dialogData) {
	raw, err := json.Marshal(d)
	if err != nil {
		b.log.Error("marshal dialog data", "chat", chatID, "user", userID, "error", err)
		return
	}
	if err := b.repo.UpsertDialogState(ctx, chatID, userID, state, string(raw)); err != nil {
		b.log.Error("upsert dialog state", "chat", chatID, "user", userID, "state", state, "error", err)
	}
}

func (b *Bot) clearDialog(ctx context.Context, chatID, userID int64) {
	if err := b.repo.DeleteDialogState(ctx, chatID, userID); err != nil {
		b.log.Warn("delete dialog state", "chat", chatID, "user", userID, "error", err)
	}
}

func parseCity(text string) string {
	if strings.TrimSpace(text) == "0" {
		return ""
	}
	return strings.TrimSpace(text)
}

func parsePriceInput(text string) (decimal.Decimal, bool) {
	s := strings.TrimSpace(text)
	s = strings.ReplaceAll(s, " ", "")
	s = strings.ReplaceAll(s, ",", ".")
	if s == "" {
		return decimal.Zero, false
	}
	d, err := decimal.NewFromString(s)
	if err != nil || d.IsNegative() {
		return decimal.Zero, false
	}
	return d, true
}

func validPrice(text string) bool {
	_, ok := parsePriceInput(text)
	return ok
}

func normalizePrice(text string) string {
	d, ok := parsePriceInput(text)
	if !ok || d.IsZero() {
		return ""
	}
	return d.String()
}

func parseOptionalPrice(s string) (*decimal.Decimal, bool) {
	if strings.TrimSpace(s) == "" {
		return nil, true
	}
	d, ok := parsePriceInput(s)
	if !ok {
		return nil, false
	}
	if d.IsZero() {
		return nil, true
	}
	return &d, true
}

func validPriceBounds(minPrice, maxPrice *decimal.Decimal) bool {
	if minPrice == nil || maxPrice == nil {
		return true
	}
	return !minPrice.GreaterThan(*maxPrice)
}

func validFieldValue(field, value string) bool {
	switch field {
	case "min_price", "max_price":
		return validPrice(value)
	default:
		return strings.TrimSpace(value) != ""
	}
}

func fieldPrompt(field string) string {
	switch field {
	case "query":
		return "Новый товар:"
	case "city":
		return "Новый город (0 — все города):"
	case "min_price":
		return "Новая мин. цена (0 — без min):"
	default:
		return "Новая макс. цена (0 — без max):"
	}
}

func orDash(v string) string {
	if v == "" {
		return "—"
	}
	return v
}

func parseID(s string) int64 {
	id, _ := strconv.ParseInt(s, 10, 64)
	return id
}

func parseDec(s string) *decimal.Decimal {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	d, err := decimal.NewFromString(s)
	if err != nil {
		return nil
	}
	return &d
}

// askCategory renders the category picker using preloaded categories when provided.
func (b *Bot) askCategory(ctx context.Context, chatID, userID int64, state string, d dialogData, cats []models.Category) {
	if cats == nil {
		var err error
		cats, err = b.parser.Categories(ctx, d.Store)
		if err != nil || len(cats) == 0 {
			if state == "edit.category" {
				b.send(ctx, chatID, "Категории недоступны.")
				b.setDialog(ctx, chatID, userID, "edit.field", d)
				b.askField(ctx, chatID)
				return
			}
			b.send(ctx, chatID, "Магазин: "+d.Store+"\nЧто ищем? (категории недоступны)")
			b.setDialog(ctx, chatID, userID, "add.query", d)
			return
		}
	}
	if d.CategoryID != 0 {
		var parent *models.Category
		for i := range cats {
			if cats[i].ID == d.CategoryID && d.IsParent {
				parent = &cats[i]
				break
			}
		}
		if parent != nil {
			rows := make([][]telego.InlineKeyboardButton, 0)
			for _, c := range cats {
				if c.ParentExtCode == parent.ExtCode {
					rows = append(rows, te.InlineKeyboardRow(telego.InlineKeyboardButton{
						Text:         c.Title,
						CallbackData: fmt.Sprintf("category:pick:%d", c.ID),
					}))
				}
			}
			rows = append(rows, te.InlineKeyboardRow(telego.InlineKeyboardButton{
				Text:         "Вся группа «" + parent.Title + "»",
				CallbackData: fmt.Sprintf("category:parent:%d", parent.ID),
			}))
			rows = append(rows, backRow())
			b.sendMarkup(ctx, chatID, "Подкатегория?", te.InlineKeyboard(rows...))
			return
		}
	}
	parents := make([]models.Category, 0, len(cats))
	for _, c := range cats {
		if c.ParentExtCode == "" {
			parents = append(parents, c)
		}
	}
	rows := make([][]telego.InlineKeyboardButton, 0, len(parents)+2)
	for _, c := range parents {
		rows = append(rows, te.InlineKeyboardRow(telego.InlineKeyboardButton{
			Text:         c.Title,
			CallbackData: fmt.Sprintf("category:pick:%d", c.ID),
		}))
	}
	rows = append(rows, te.InlineKeyboardRow(telego.InlineKeyboardButton{
		Text:         "Все категории",
		CallbackData: "category:all",
	}))
	rows = append(rows, backRow())
	b.sendMarkup(ctx, chatID, "Категория? (можно пропустить)", te.InlineKeyboard(rows...))
}

// handleCategoryPick advances the category picker.
func (b *Bot) handleCategoryPick(ctx context.Context, cb *telego.CallbackQuery, chatID int64, parts []string, state string, d dialogData) {
	if (state != "add.category" && state != "edit.category") || len(parts) < 2 {
		return
	}
	userID := cb.From.ID
	if parts[1] == "all" {
		d.Category = ""
		d.CategoryID = 0
		d.IsParent = false
		if state == "edit.category" {
			b.applyCategoryEdit(ctx, cb, chatID, d)
			return
		}
		b.setDialog(ctx, chatID, userID, "add.query", d)
		b.askQuery(ctx, chatID, d)
		return
	}
	if len(parts) < 3 {
		return
	}
	isParent := parts[1] == "parent"
	selID := parseID(parts[2])
	if selID == 0 {
		return
	}
	cats, err := b.parser.Categories(ctx, d.Store)
	if err != nil {
		b.send(ctx, chatID, "Категории недоступны.")
		return
	}
	var picked *models.Category
	for i := range cats {
		if cats[i].ID == selID {
			picked = &cats[i]
			break
		}
	}
	if picked == nil {
		return
	}
	d.Category = picked.Title
	d.CategoryID = picked.ID
	d.IsParent = isParent
	if state == "edit.category" && (isParent || !picked.HasChildren) {
		b.applyCategoryEdit(ctx, cb, chatID, d)
		return
	}
	if isParent {
		b.setDialog(ctx, chatID, userID, "add.query", d)
		b.askQuery(ctx, chatID, d)
		return
	}
	if picked.HasChildren {
		d.IsParent = true
		b.setDialog(ctx, chatID, userID, state, d)
		b.askCategory(ctx, chatID, userID, state, d, cats)
		return
	}
	b.setDialog(ctx, chatID, userID, "add.query", d)
	b.askQuery(ctx, chatID, d)
}

// applyCategoryEdit stores the picked category.
func (b *Bot) applyCategoryEdit(ctx context.Context, cb *telego.CallbackQuery, chatID int64, d dialogData) {
	userID := cb.From.ID
	rule, err := b.repo.GetRule(ctx, d.RuleID, userID)
	if err != nil {
		b.send(ctx, chatID, "Правило не найдено.")
		b.clearDialog(ctx, chatID, userID)
		return
	}
	rule.Category = models.CategoryRef{ID: d.CategoryID, Title: d.Category, IsParent: d.IsParent}.Encode()
	if err := b.repo.UpdateRule(ctx, rule); err != nil {
		b.log.Error("update rule", "error", err)
		b.send(ctx, chatID, "Ошибка при сохранении.")
		return
	}
	b.clearDialog(ctx, chatID, userID)
	b.send(ctx, chatID, "Правило обновлено.")
}

// handleMenu routes the main menu buttons.
func (b *Bot) handleMenu(ctx context.Context, cb *telego.CallbackQuery, chatID int64, action string) {
	switch action {
	case "add":
		b.startAdd(ctx, chatID, cb.From.ID)
	case "list":
		b.listRules(ctx, chatID, cb.From.ID)
	case "edit":
		b.startEdit(ctx, chatID, cb.From.ID)
	}
}
