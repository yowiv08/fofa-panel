package backend

import (
	"database/sql"
	"fmt"
	"time"
)

type tokenReservation struct {
	ID    string
	Token APIToken
}

// Admission is atomic: one accepted call consumes one request, and a search
// reserves its maximum returned rows before any FOFA work can start.
func (s *Store) beginTokenRequest(key string, rows int64) (tokenReservation, error) {
	var reservation tokenReservation
	if rows < 0 || rows > int64(s.maxPageSize()) {
		return reservation, NewError(400, "invalid_pagination", "查询条数无效")
	}
	err := s.authTransaction(func(tx *sql.Tx) error {
		if !s.hasTableLocked("api_token_policies") || !s.hasTableLocked("api_token_requests") {
			return migrationRequiredError("当前数据库缺少 API Token 策略表，请先在“设置 → 数据库迁移”中执行迁移")
		}
		token, err := activeAPIToken(tx, key)
		if err != nil {
			return err
		}
		if token.RemainingRequests != nil && *token.RemainingRequests == 0 {
			return NewError(429, "token_request_limit", "API Token 请求次数已用完")
		}
		if rows > 0 && token.RemainingData != nil && *token.RemainingData < rows {
			return NewError(402, "token_data_limit", fmt.Sprintf("API Token 剩余查询量 %d 条，本次请求 %d 条", *token.RemainingData, rows))
		}
		if token.UsedRequests >= maxTokenLimit || rows > maxTokenLimit-token.UsedData-token.ReservedData {
			return NewError(429, "token_counter_limit", "API Token 已达到计数上限，请重置用量")
		}
		now := time.Now().UTC()
		if _, err = tx.Exec("UPDATE api_token_policies SET used_requests=used_requests+1 WHERE token_id=?", token.ID); err != nil {
			return err
		}
		if _, err = tx.Exec("UPDATE api_tokens SET last_used_at=? WHERE id=?", timeText(now), token.ID); err != nil {
			return err
		}
		if rows > 0 {
			reservation.ID = NewID()
			if _, err = tx.Exec("INSERT INTO api_token_requests(id,token_id,reserved_data,created_at) VALUES(?,?,?,?)", reservation.ID, token.ID, rows, timeText(now)); err != nil {
				return err
			}
			token.ReservedData += rows
			token.PendingRequests++
		}
		token.UsedRequests++
		token.LastUsedAt = &now
		token.summarize()
		reservation.Token = token
		return nil
	})
	return reservation, err
}

// A request that fails before job creation returns its reserved data. Requests
// attached to a job are settled by the job transaction, even after disconnect.
func (s *Store) releaseUnattachedTokenRequest(id string) error {
	if id == "" {
		return nil
	}
	return s.authTransaction(func(tx *sql.Tx) error {
		_, err := tx.Exec("DELETE FROM api_token_requests WHERE id=? AND job_id IS NULL", id)
		return err
	})
}

func attachTokenRequest(tx *sql.Tx, id, jobID string) error {
	if id == "" {
		return nil
	}
	result, err := tx.Exec("UPDATE api_token_requests SET job_id=? WHERE id=? AND job_id IS NULL", jobID, id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return NewError(401, "invalid_key", "API Token 已删除或请求已结束")
	}
	// The shared task may have finished between selection and attachment.
	return settleJobTokenRequests(tx, jobID)
}

func (s *Store) attachTokenRequest(id, jobID string) error {
	if id == "" {
		return nil
	}
	return s.authTransaction(func(tx *sql.Tx) error { return attachTokenRequest(tx, id, jobID) })
}

func (s *Store) saveNewJob(job Job, reservationID string) error {
	return s.update(func(state *State) error {
		state.Jobs[job.ID] = job
		return nil
	}, func(tx *sql.Tx) error { return attachTokenRequest(tx, reservationID, job.ID) })
}

// The terminal job state and its usage settlement commit together. A reused
// task can have several callers; each consumes the rows returned to that caller.
func settleJobTokenRequests(tx *sql.Tx, jobID string) error {
	var status string
	if err := tx.QueryRow("SELECT status FROM jobs WHERE id=?", jobID).Scan(&status); err != nil {
		return err
	}
	if status != "succeeded" && status != "failed" && status != "cancelled" {
		return nil
	}
	rows, err := tx.Query("SELECT token_id,reserved_data FROM api_token_requests WHERE job_id=?", jobID)
	if err != nil {
		return err
	}
	type pending struct {
		token string
		limit int64
	}
	var requests []pending
	for rows.Next() {
		var request pending
		if err = rows.Scan(&request.token, &request.limit); err != nil {
			rows.Close()
			return err
		}
		requests = append(requests, request)
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(requests) == 0 {
		return err
	}
	var returned int64
	if status == "succeeded" {
		var raw string
		if err = tx.QueryRow("SELECT result_json FROM search_results WHERE job_id=?", jobID).Scan(&raw); err != nil {
			return err
		}
		var result SearchResult
		if decodeJSON([]byte(raw), &result) != nil || result.Returned != len(result.Results) {
			return fmt.Errorf("invalid result for token usage settlement")
		}
		returned = int64(result.Returned)
	}
	for _, request := range requests {
		if returned > request.limit {
			return fmt.Errorf("returned data exceeds token reservation")
		}
		if _, err = tx.Exec("UPDATE api_token_policies SET used_data=used_data+? WHERE token_id=?", returned, request.token); err != nil {
			return err
		}
	}
	_, err = tx.Exec("DELETE FROM api_token_requests WHERE job_id=?", jobID)
	return err
}

func (s *Store) recoverTokenRequests() error {
	return s.authTransaction(func(tx *sql.Tx) error {
		if !s.hasTableLocked("api_token_requests") || !s.hasTableLocked("api_token_policies") {
			return nil
		}
		// No job could start without committing the attachment in its transaction.
		if _, err := tx.Exec("DELETE FROM api_token_requests WHERE job_id IS NULL"); err != nil {
			return err
		}
		rows, err := tx.Query("SELECT DISTINCT job_id FROM api_token_requests")
		if err != nil {
			return err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err = settleJobTokenRequests(tx, id); err != nil {
				return err
			}
		}
		return nil
	})
}

func applyTokenQuota(info map[string]any, token APIToken) {
	for field, remaining := range map[string]*int64{"remain_api_query": token.RemainingRequests, "remain_api_data": token.RemainingData} {
		if remaining == nil {
			continue
		}
		pool, _ := info[field].(*int64)
		if *remaining == 0 || (pool != nil && (*pool < 0 || *pool > *remaining)) {
			info[field] = remaining
		}
	}
}
