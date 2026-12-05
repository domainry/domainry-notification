package inboxstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/domainry/domainry-foundation/mutation"
	"github.com/domainry/domainry-notification/internal/domain/inbox/service"
	notification "github.com/domainry/domainry-notification/internal/domain/notification/model"
	"github.com/domainry/domainry-notification/internal/infrastructure/persistence/database/timejson"
	"github.com/domainry/domainry-orm/query"
	"github.com/domainry/domainry-orm/sqlhost"
)

var _ inbox.SavedViewStore = (*Store)(nil)

const (
	notificationUserSettingsTable = "_notification_user_settings"
	savedViewSettingKind          = "saved_view"
)

func (s *Store) ListSavedViews(ctx context.Context, tenantID notification.TenantID, recipientID notification.UserID) ([]inbox.SavedView, error) {
	if tenantID == "" || recipientID == "" {
		return nil, fmt.Errorf("notification saved-view owner identity is required")
	}
	if err := s.requireTenant(tenantID); err != nil {
		return nil, err
	}
	ctx = s.tenantScope.Context(ctx, tenantID)
	predicate := query.And(query.Equal("recipient_user_id", recipientID.String()), query.Equal("setting_kind", savedViewSettingKind))
	queryValue, args, err := query.NewTenantSelectBuilder(s.Renderer, notificationUserSettingsTable, tenantID.String()).Columns("payload_json").Where(predicate).OrderBy(query.Ascending("setting_key")).Build()
	if err != nil {
		return nil, err
	}
	rows, err := s.Database.QueryContext(ctx, queryValue, args...)
	if err != nil {
		return nil, fmt.Errorf("list notification inbox saved views: %w", err)
	}
	defer rows.Close()
	values := []inbox.SavedView{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var value inbox.SavedView
		if err := timejson.Unmarshal([]byte(raw), &value); err != nil {
			return nil, fmt.Errorf("decode notification inbox saved view: %w", err)
		}
		values = append(values, value)
	}
	return values, rows.Err()
}

func (s *Store) SaveSavedView(ctx context.Context, tenantID notification.TenantID, recipientID notification.UserID, value inbox.SavedView) (inbox.SavedView, error) {
	value.Key = strings.TrimSpace(value.Key)
	if tenantID == "" || recipientID == "" || value.Key == "" {
		return inbox.SavedView{}, fmt.Errorf("notification saved-view identity is required")
	}
	if err := s.requireTenant(tenantID); err != nil {
		return inbox.SavedView{}, err
	}
	ctx = s.tenantScope.Context(ctx, tenantID)
	raw, err := timejson.Marshal(value)
	if err != nil {
		return inbox.SavedView{}, fmt.Errorf("encode notification inbox saved view: %w", err)
	}
	tx, err := s.Database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return inbox.SavedView{}, err
	}
	defer tx.Rollback()
	exists, err := s.savedViewExists(ctx, tx, tenantID, recipientID, value.Key)
	if err != nil {
		return inbox.SavedView{}, err
	}
	if !exists {
		_, err = s.TenantInsert(ctx, tx, tenantID.String(), notificationUserSettingsTable, []string{"tenant_id", "recipient_user_id", "setting_kind", "setting_key", "payload_json", "updated_by", "created_at", "updated_at"},
			tenantID.String(), recipientID.String(), savedViewSettingKind, value.Key, string(raw), recipientID.String(), notification.TimestampMillis(value.CreatedAt), notification.TimestampMillis(value.UpdatedAt))
		if err != nil {
			return inbox.SavedView{}, fmt.Errorf("insert notification inbox saved view: %w", err)
		}
		return value, tx.Commit()
	}
	predicate := query.And(query.Equal("recipient_user_id", recipientID.String()), query.Equal("setting_kind", savedViewSettingKind), query.Equal("setting_key", value.Key))
	queryValue, args, err := query.NewTenantUpdateBuilder(s.Renderer, notificationUserSettingsTable, tenantID.String()).Set("payload_json", string(raw)).Set("updated_by", recipientID.String()).Set("updated_at", notification.TimestampMillis(value.UpdatedAt)).Where(predicate).Build()
	if err != nil {
		return inbox.SavedView{}, err
	}
	result, err := tx.ExecContext(ctx, queryValue, args...)
	if err != nil {
		return inbox.SavedView{}, fmt.Errorf("update notification inbox saved view: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return inbox.SavedView{}, err
	}
	if count != 1 {
		return inbox.SavedView{}, mutation.MutationConflict("notification_inbox_saved_view", value.Key, mutation.MutationConflictOptimistic, nil)
	}
	return value, tx.Commit()
}

func (s *Store) DeleteSavedView(ctx context.Context, tenantID notification.TenantID, recipientID notification.UserID, key string) (bool, error) {
	key = strings.TrimSpace(key)
	if tenantID == "" || recipientID == "" || key == "" {
		return false, fmt.Errorf("notification saved-view identity is required")
	}
	if err := s.requireTenant(tenantID); err != nil {
		return false, err
	}
	ctx = s.tenantScope.Context(ctx, tenantID)
	tx, err := s.Database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	exists, err := s.savedViewExists(ctx, tx, tenantID, recipientID, key)
	if err != nil || !exists {
		return false, err
	}
	predicate := query.And(query.Equal("recipient_user_id", recipientID.String()), query.Equal("setting_kind", savedViewSettingKind), query.Equal("setting_key", key))
	queryValue, args, err := query.NewTenantDeleteBuilder(s.Renderer, notificationUserSettingsTable, tenantID.String()).Where(predicate).Build()
	if err != nil {
		return false, err
	}
	result, err := tx.ExecContext(ctx, queryValue, args...)
	if err != nil {
		return false, fmt.Errorf("delete notification inbox saved view: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil || count != 1 {
		return false, err
	}
	return true, tx.Commit()
}

func (s *Store) savedViewExists(ctx context.Context, queryer sqlhost.Queryer, tenantID notification.TenantID, recipientID notification.UserID, key string) (bool, error) {
	predicate := query.And(query.Equal("recipient_user_id", recipientID.String()), query.Equal("setting_kind", savedViewSettingKind), query.Equal("setting_key", key))
	statement, args, err := query.NewTenantSelectBuilder(s.Renderer, notificationUserSettingsTable, tenantID.String()).Columns("setting_key").Where(predicate).Build()
	if err != nil {
		return false, err
	}
	var foundKey string
	err = queryer.QueryRowContext(ctx, statement, args...).Scan(&foundKey)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}
