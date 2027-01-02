package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"ssh-manager-mcp/internal/models"
)

var (
	// ErrNetworkLinkExists 表示这条方向的互通登记已经存在。
	ErrNetworkLinkExists = errors.New("这条互通的局域网登记已存在")
	// ErrNetworkLinkNotFound 表示要删除的互通登记不存在。
	ErrNetworkLinkNotFound = errors.New("这条互通的局域网登记不存在")
)

// NetworkLinkInput 是一次写入互通登记的方向与备注。名字使用 owner 登记
// 的网络名，写入时去掉首尾空白。
type NetworkLinkInput struct {
	From string
	To   string
	Note string
}

// AddNetworkLink 登记一条有方向的互通关系。网络、方向与审计在同一个事务
// 里提交。
func (s *Store) AddNetworkLink(fromName, toName, note string, source WriteSource) (*models.NetworkLink, error) {
	links, err := s.AddNetworkLinks([]NetworkLinkInput{{From: fromName, To: toName, Note: note}}, source)
	if err != nil {
		return nil, err
	}
	return links[0], nil
}

// AddNetworkLinks 在同一个事务里登记一条或多条互通关系，供「--both」两
// 个方向要么一起成功、要么一起失败。
func (s *Store) AddNetworkLinks(inputs []NetworkLinkInput, source WriteSource) ([]*models.NetworkLink, error) {
	if s.readOnly {
		return nil, ErrReadOnly
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	out := make([]*models.NetworkLink, 0, len(inputs))
	for _, input := range inputs {
		link, err := addNetworkLinkTx(tx, input.From, input.To, input.Note, source)
		if err != nil {
			return nil, err
		}
		out = append(out, link)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// RemoveNetworkLink 删除一条方向的互通登记，并写审计。
func (s *Store) RemoveNetworkLink(fromName, toName string, source WriteSource) error {
	return s.RemoveNetworkLinks([]NetworkLinkInput{{From: fromName, To: toName}}, source)
}

// RemoveNetworkLinks 在同一个事务里删除一条或多条互通关系。
func (s *Store) RemoveNetworkLinks(inputs []NetworkLinkInput, source WriteSource) error {
	if s.readOnly {
		return ErrReadOnly
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, input := range inputs {
		if err := removeNetworkLinkTx(tx, input.From, input.To, source); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListNetworkLinks 返回全部互通登记，按起点网络名、目标网络名排序。
func (s *Store) ListNetworkLinks() ([]*models.NetworkLink, error) {
	rows, err := s.db.Query(`
		SELECT link.from_network_id, from_network.name, link.to_network_id, to_network.name,
		       link.note, link.created_at, link.updated_at
		FROM network_links link
		JOIN networks from_network ON from_network.id=link.from_network_id
		JOIN networks to_network ON to_network.id=link.to_network_id
		ORDER BY from_network.name, to_network.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*models.NetworkLink, 0)
	for rows.Next() {
		var link models.NetworkLink
		var createdAt, updatedAt int64
		if err := rows.Scan(
			&link.FromNetworkID, &link.FromNetworkName, &link.ToNetworkID, &link.ToNetworkName,
			&link.Note, &createdAt, &updatedAt,
		); err != nil {
			return nil, err
		}
		link.CreatedAt, link.UpdatedAt = time.Unix(createdAt, 0), time.Unix(updatedAt, 0)
		out = append(out, &link)
	}
	return out, rows.Err()
}

// addNetworkLinkTx 校验并写入一条互通登记，可在调用方的外层事务里使用。
func addNetworkLinkTx(
	tx *sql.Tx, fromName, toName, note string, source WriteSource,
) (*models.NetworkLink, error) {
	fromName, toName = strings.TrimSpace(fromName), strings.TrimSpace(toName)
	from, err := networkByNameTx(tx, fromName)
	if err != nil {
		return nil, err
	}
	to, err := networkByNameTx(tx, toName)
	if err != nil {
		return nil, err
	}
	link, _, err := addNetworkLinkNetworksTx(tx, from, to, note, source, false)
	return link, err
}

// addNetworkLinkNetworksTx 校验并写入一条互通登记，两端用网络对象给
// 出，可在调用方的外层事务里使用。skipExisting 为真时，这条方向的互通
// 已经登记就视为已写入（建议应用需要可重复执行）；为假时报已存在。
func addNetworkLinkNetworksTx(
	tx *sql.Tx, from, to *models.Network, note string, source WriteSource, skipExisting bool,
) (*models.NetworkLink, bool, error) {
	note = strings.TrimSpace(note)
	if from.ID == to.ID {
		return nil, false, &TopologyValidationError{Message: "互通的局域网两端不能是同一个网络"}
	}
	if from.Type != models.NetworkPhysical && from.Type != models.NetworkVirtual {
		return nil, false, &TopologyValidationError{Message: "互通起点必须是物理局域网或虚拟局域网"}
	}
	if to.Type != models.NetworkPhysical {
		return nil, false, &TopologyValidationError{Message: "互通目标必须是物理局域网"}
	}
	var count int
	if err := tx.QueryRow(
		`SELECT COUNT(*) FROM network_links WHERE from_network_id=? AND to_network_id=?`,
		from.ID, to.ID,
	).Scan(&count); err != nil {
		return nil, false, err
	}
	if count > 0 {
		if skipExisting {
			return nil, true, nil
		}
		return nil, false, fmt.Errorf("%w：%s → %s", ErrNetworkLinkExists, from.Name, to.Name)
	}
	ts := now()
	link := &models.NetworkLink{
		FromNetworkID: from.ID, FromNetworkName: from.Name,
		ToNetworkID: to.ID, ToNetworkName: to.Name,
		Note: note, CreatedAt: time.Unix(ts, 0), UpdatedAt: time.Unix(ts, 0),
	}
	if _, err := tx.Exec(`
		INSERT INTO network_links(from_network_id,to_network_id,note,created_at,updated_at)
		VALUES(?,?,?,?,?)`,
		link.FromNetworkID, link.ToNetworkID, link.Note, link.CreatedAt.Unix(), link.UpdatedAt.Unix(),
	); err != nil {
		return nil, false, err
	}
	if err := writeTopologyAuditSourceTx(tx, time.Unix(ts, 0), "network-link.add", map[string]any{
		"from": link.FromNetworkName, "to": link.ToNetworkName, "note": link.Note,
	}, source); err != nil {
		return nil, false, err
	}
	return link, false, nil
}

func removeNetworkLinkTx(tx *sql.Tx, fromName, toName string, source WriteSource) error {
	fromName, toName = strings.TrimSpace(fromName), strings.TrimSpace(toName)
	from, err := networkByNameTx(tx, fromName)
	if err != nil {
		return err
	}
	to, err := networkByNameTx(tx, toName)
	if err != nil {
		return err
	}
	result, err := tx.Exec(
		`DELETE FROM network_links WHERE from_network_id=? AND to_network_id=?`,
		from.ID, to.ID,
	)
	if err != nil {
		return err
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if deleted == 0 {
		return fmt.Errorf("%w：%s → %s", ErrNetworkLinkNotFound, from.Name, to.Name)
	}
	return writeTopologyAuditSourceTx(tx, time.Unix(now(), 0), "network-link.remove", map[string]any{
		"from": from.Name, "to": to.Name,
	}, source)
}
