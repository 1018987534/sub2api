package qqactivity

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Alias r is an invitation reward. Both identities must match an actually
// credited newcomer reward; eligibility or a pending row is not payment proof.
const invitationNewcomerPaid = `EXISTS(SELECT 1 FROM qq_activity_rewards n WHERE n.kind='newcomer' AND n.status='paid' AND n.subject_qq=r.subject_qq AND n.subject_user_id=r.subject_user_id)`

func memberState(ctx context.Context, q queryer, qq string) (level *int, legacy, robot, inGroup bool, joined time.Time, err error) {
	err = q.QueryRowContext(ctx, `SELECT COALESCE(BOOL_OR(legacy),FALSE),COALESCE(BOOL_OR(is_robot),FALSE),COALESCE(BOOL_OR(in_group),FALSE),COALESCE(MIN(first_joined_at),NOW()) FROM qq_activity_members WHERE qq=$1`, qq).Scan(&legacy, &robot, &inGroup, &joined)
	if err != nil {
		return
	}
	var n sql.NullInt64
	e := q.QueryRowContext(ctx, `SELECT qq_level FROM qq_activity_members WHERE qq=$1 ORDER BY level_checked_at DESC NULLS LAST LIMIT 1`, qq).Scan(&n)
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		err = e
		return
	}
	if n.Valid && n.Int64 > 0 {
		v := int(n.Int64)
		level = &v
	}
	return
}

func (s *Store) reconcile(ctx context.Context, tx *sql.Tx, qq string, c Config) error {
	var userID int64
	var status string
	var registered time.Time
	var baseline, firstBinding bool
	err := tx.QueryRowContext(ctx, `SELECT b.user_id,u.status,u.created_at,EXISTS(SELECT 1 FROM qq_activity_baseline_users x WHERE x.user_id=u.id OR lower(btrim(x.email))=lower(btrim(u.email))),EXISTS(SELECT 1 FROM qq_activity_first_bindings f WHERE f.qq=b.qq AND f.user_id=b.user_id AND f.closed_at IS NULL) FROM qq_activity_bindings b JOIN users u ON u.id=b.user_id AND u.deleted_at IS NULL WHERE b.qq=$1 AND b.status='active'`, qq).Scan(&userID, &status, &registered, &baseline, &firstBinding)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if status != "active" {
		return nil
	}
	level, legacy, robot, inGroup, joined, err := memberState(ctx, tx, qq)
	if err != nil {
		return err
	}
	canQualify := WithinCampaign(c, time.Now()) && (c.Status == "active" || c.Status == "paused")
	if canQualify && firstBinding && inGroup && NewcomerQualifies(baseline || legacy, c.StartedAt != nil && joined.After(*c.StartedAt), c.StartedAt != nil && registered.After(*c.StartedAt), level, robot) {
		if _, err = tx.ExecContext(ctx, `INSERT INTO qq_activity_rewards(kind,recipient_qq,recipient_user_id,subject_qq,subject_user_id) VALUES('newcomer',$1,$2,$1,$2) ON CONFLICT DO NOTHING`, qq, userID); err != nil {
			return err
		}
	}
	var inviter, evidenceType, evidenceKey string
	var qualified sql.NullTime
	var inviteJoined time.Time
	var inviterUser, originalInvitee sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT inviter_qq,evidence_type,evidence_key,qualified_at,joined_at,inviter_user_id,invitee_user_id FROM qq_activity_invitations WHERE invitee_qq=$1 FOR UPDATE`, qq).Scan(&inviter, &evidenceType, &evidenceKey, &qualified, &inviteJoined, &inviterUser, &originalInvitee)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	evidence := ValidQQ(inviter) && evidenceKey != "" && (evidenceType == "direct_invite_pinned" || evidenceType == "admin_verified")
	if originalInvitee.Valid && originalInvitee.Int64 != userID {
		return nil // A replacement account cannot rewrite the original subject.
	}
	if ValidQQ(inviter) && !inviterUser.Valid {
		e := tx.QueryRowContext(ctx, `SELECT user_id FROM qq_activity_binding_history WHERE qq=$1 ORDER BY CASE WHEN bound_at<=$2 THEN 0 ELSE 1 END,CASE WHEN bound_at<=$2 THEN bound_at END DESC,bound_at,id LIMIT 1`, inviter, inviteJoined).Scan(&inviterUser)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return e
		}
	}
	self := inviter == qq || (inviterUser.Valid && inviterUser.Int64 == userID)
	var crossed bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM qq_activity_binding_history a JOIN qq_activity_binding_history b ON a.user_id=b.user_id OR (a.email_digest<>'' AND a.email_digest=b.email_digest) WHERE a.qq=$1 AND b.qq=$2)`, inviter, qq).Scan(&crossed); err != nil {
		return err
	}
	self = self || crossed
	var newcomerStatus sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT status FROM qq_activity_rewards WHERE kind='newcomer' AND subject_qq=$1 AND subject_user_id=$2`, qq, userID).Scan(&newcomerStatus)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	state, reason := "awaiting_evidence", "invitation_provenance_unknown"
	if evidence {
		state, reason = "awaiting_level", "invitee_level_unknown"
		if level != nil && *level < 16 {
			reason = "invitee_level_below_16"
		}
		if self {
			state, reason = "ineligible", "self_invitation"
		}
	}
	invitationQualifies := InvitationQualifies(evidence, inGroup, true, level, robot, self)
	if canQualify && newcomerStatus.Valid && invitationQualifies && WithinCampaign(c, inviteJoined) {
		if _, err = tx.ExecContext(ctx, `UPDATE qq_activity_invitations SET qualified_at=COALESCE(qualified_at,NOW()) WHERE invitee_qq=$1`, qq); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO qq_activity_rewards(kind,recipient_qq,recipient_user_id,subject_qq,subject_user_id) VALUES('invitation',$1,$2,$3,$4) ON CONFLICT DO NOTHING`, inviter, inviterUser, qq, userID); err != nil {
			return err
		}
		state, reason = "pending", ""
		if !inviterUser.Valid {
			state = "awaiting_inviter"
		}
	} else if qualified.Valid {
		state, reason = "pending", ""
		if !inviterUser.Valid {
			state = "awaiting_inviter"
		}
	}
	if (invitationQualifies || qualified.Valid) && newcomerStatus.String != "paid" {
		state, reason = "awaiting_newcomer", "invitee_newcomer_unpaid"
	}
	_, err = tx.ExecContext(ctx, `UPDATE qq_activity_invitations SET invitee_user_id=COALESCE(invitee_user_id,$1),inviter_user_id=COALESCE(inviter_user_id,$5),status=CASE WHEN status='paid' THEN status ELSE $2 END,reason=CASE WHEN status='paid' THEN reason ELSE $3 END,updated_at=NOW() WHERE invitee_qq=$4`, userID, state, reason, qq, inviterUser)
	return err
}

// resolvePaidInvitations selects one recipient after the matching newcomer was
// credited. Website relationships take precedence and require an active QQ
// binding; only an absent website inviter permits the original QQ fallback.
// Keep the first QQ evidence intact and never rewrite an already paid reward.
func resolvePaidInvitations(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT n.subject_qq,n.subject_user_id,i.inviter_qq,i.inviter_user_id,i.evidence_type,i.evidence_key,i.joined_at,a.inviter_id,COALESCE(b.qq,'')
		FROM qq_activity_rewards n
		JOIN qq_activity_invitations i ON i.invitee_qq=n.subject_qq AND (i.invitee_user_id IS NULL OR i.invitee_user_id=n.subject_user_id)
		LEFT JOIN user_affiliates a ON a.user_id=n.subject_user_id
		LEFT JOIN qq_activity_bindings b ON b.user_id=a.inviter_id AND b.status='active'
		WHERE n.kind='newcomer' AND n.status='paid' AND i.status<>'paid'
		AND NOT EXISTS(SELECT 1 FROM qq_activity_rewards r WHERE r.kind='invitation' AND r.status='paid' AND (r.subject_qq=n.subject_qq OR r.subject_user_id=n.subject_user_id))
		ORDER BY n.id`)
	if err != nil {
		return err
	}
	type invitation struct {
		qq, inviter, evidenceType, evidenceKey, websiteQQ string
		userID                                            int64
		inviterUser, websiteUser                          sql.NullInt64
		joined                                            time.Time
	}
	var invitations []invitation
	for rows.Next() {
		var i invitation
		if err = rows.Scan(&i.qq, &i.userID, &i.inviter, &i.inviterUser, &i.evidenceType, &i.evidenceKey, &i.joined, &i.websiteUser, &i.websiteQQ); err != nil {
			rows.Close()
			return err
		}
		invitations = append(invitations, i)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, i := range invitations {
		inviter, user := i.inviter, i.inviterUser
		evidence := ValidQQ(inviter) && i.evidenceKey != "" && (i.evidenceType == "direct_invite_pinned" || i.evidenceType == "admin_verified")
		if i.websiteUser.Valid {
			inviter, user = i.websiteQQ, i.websiteUser
			evidence = ValidQQ(inviter)
		} else if evidence && !user.Valid {
			err = tx.QueryRowContext(ctx, `SELECT user_id FROM qq_activity_binding_history WHERE qq=$1 ORDER BY CASE WHEN bound_at<=$2 THEN 0 ELSE 1 END,CASE WHEN bound_at<=$2 THEN bound_at END DESC,bound_at,id LIMIT 1`, inviter, i.joined).Scan(&user)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		self := inviter == i.qq || (user.Valid && user.Int64 == i.userID)
		if ValidQQ(inviter) {
			var crossed bool
			if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM qq_activity_binding_history a JOIN qq_activity_binding_history b ON a.user_id=b.user_id OR (a.email_digest<>'' AND a.email_digest=b.email_digest) WHERE a.qq=$1 AND b.qq=$2)`, inviter, i.qq).Scan(&crossed); err != nil {
				return err
			}
			self = self || crossed
		}
		state, reason := "awaiting_evidence", "invitation_provenance_unknown"
		if i.websiteUser.Valid && !evidence {
			state, reason = "awaiting_inviter", "website_inviter_not_bound"
		}
		if evidence {
			state, reason = "pending", ""
			if !user.Valid {
				state = "awaiting_inviter"
			}
		}
		if self {
			state, reason = "ineligible", "self_invitation"
		}
		recipient := user
		if !evidence || self {
			recipient = sql.NullInt64{}
		}
		// Re-resolve pending rows too: an earlier QQ candidate must not win
		// because newcomer or invitation payments were temporarily disabled.
		if _, err = tx.ExecContext(ctx, `UPDATE qq_activity_rewards SET recipient_qq=$1,recipient_user_id=$2 WHERE kind='invitation' AND subject_qq=$3 AND subject_user_id=$4 AND status='pending'`, inviter, recipient, i.qq, i.userID); err != nil {
			return err
		}
		if evidence && !self {
			if _, err = tx.ExecContext(ctx, `INSERT INTO qq_activity_rewards(kind,recipient_qq,recipient_user_id,subject_qq,subject_user_id) VALUES('invitation',$1,$2,$3,$4) ON CONFLICT DO NOTHING`, inviter, recipient, i.qq, i.userID); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE qq_activity_invitations SET qualified_at=COALESCE(qualified_at,NOW()) WHERE invitee_qq=$1`, i.qq); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, `UPDATE qq_activity_invitations SET invitee_user_id=COALESCE(invitee_user_id,$1),status=$2,reason=$3,updated_at=NOW() WHERE invitee_qq=$4 AND status<>'paid'`, i.userID, state, reason, i.qq); err != nil {
			return err
		}
	}
	return nil
}

// settle credits newcomers first, then invitations backed by the same QQ/user's
// paid newcomer reward. Both stages share one transaction, including notices.
// Paused campaigns retain rows; late inviter bindings may settle after the end.
func (s *Store) settle(ctx context.Context, tx *sql.Tx, c Config) ([]int64, error) {
	if _, err := tx.ExecContext(ctx, `WITH candidates AS (
		SELECT r.id,(SELECT h.user_id FROM qq_activity_binding_history h WHERE h.qq=r.recipient_qq ORDER BY CASE WHEN h.bound_at<=r.qualified_at THEN 0 ELSE 1 END,CASE WHEN h.bound_at<=r.qualified_at THEN h.bound_at END DESC,h.bound_at,h.id LIMIT 1) AS user_id
		FROM qq_activity_rewards r WHERE r.status='pending' AND r.recipient_user_id IS NULL)
		UPDATE qq_activity_rewards r SET recipient_user_id=c.user_id FROM candidates c
		WHERE r.id=c.id AND c.user_id IS NOT NULL AND (r.kind<>'invitation' OR (c.user_id<>r.subject_user_id AND NOT EXISTS(
		SELECT 1 FROM qq_activity_binding_history a JOIN qq_activity_binding_history b ON a.user_id=b.user_id OR (a.email_digest<>'' AND a.email_digest=b.email_digest)
		WHERE a.qq=r.recipient_qq AND b.qq=r.subject_qq)))`); err != nil {
		return nil, err
	}
	if c.Status != "active" && c.Status != "ended" {
		return nil, nil
	}
	var changed []int64
	for _, kind := range []string{"newcomer", "invitation"} {
		if kind == "invitation" {
			// Also bring historical pending invitations under the payment gate.
			if _, err := tx.ExecContext(ctx, `UPDATE qq_activity_invitations i SET status=CASE WHEN `+invitationNewcomerPaid+` THEN CASE WHEN r.recipient_user_id IS NULL THEN 'awaiting_inviter' ELSE 'pending' END ELSE 'awaiting_newcomer' END,reason=CASE WHEN `+invitationNewcomerPaid+` THEN '' ELSE 'invitee_newcomer_unpaid' END,updated_at=NOW() FROM qq_activity_rewards r WHERE r.kind='invitation' AND r.status='pending' AND i.invitee_qq=r.subject_qq AND i.invitee_user_id=r.subject_user_id AND i.status<>'paid'`); err != nil {
				return nil, err
			}
			if err := resolvePaidInvitations(ctx, tx); err != nil {
				return nil, err
			}
		}
		if (kind == "newcomer" && !c.NewcomerEnabled) || (kind == "invitation" && !c.InvitationEnabled) {
			continue
		}
		ids, err := s.settleKind(ctx, tx, kind)
		if err != nil {
			return nil, err
		}
		changed = append(changed, ids...)
	}
	return changed, nil
}

func (s *Store) settleKind(ctx context.Context, tx *sql.Tx, kind string) ([]int64, error) {
	gate := ""
	if kind == "invitation" {
		gate = " AND " + invitationNewcomerPaid
	}
	// Separate batches prevent blocked invitations (or disabled newcomers)
	// from occupying the limit and starving payable rewards.
	rows, err := tx.QueryContext(ctx, `SELECT r.id,r.kind,r.recipient_qq,r.recipient_user_id,r.subject_qq,r.subject_user_id FROM qq_activity_rewards r JOIN users u ON u.id=r.recipient_user_id AND u.deleted_at IS NULL AND u.status='active' WHERE r.status='pending' AND r.kind=$1 AND NOT EXISTS(SELECT 1 FROM qq_activity_bindings b WHERE b.qq=r.recipient_qq AND b.user_id=r.recipient_user_id AND b.status='locked')`+gate+` ORDER BY r.recipient_user_id,r.id LIMIT 100 FOR UPDATE OF r`, kind)
	if err != nil {
		return nil, err
	}
	type payment struct {
		id, userID, subjectUser int64
		kind, qq, subjectQQ     string
	}
	var payments []payment
	for rows.Next() {
		var p payment
		if err = rows.Scan(&p.id, &p.kind, &p.qq, &p.userID, &p.subjectQQ, &p.subjectUser); err != nil {
			rows.Close()
			return nil, err
		}
		payments = append(payments, p)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	changed := []int64{}
	for _, p := range payments {
		var before, after float64
		if p.kind == "newcomer" {
			if err = tx.QueryRowContext(ctx, `UPDATE users SET balance=balance+2,updated_at=NOW() WHERE id=$1 AND status='active' AND deleted_at IS NULL RETURNING (balance-2)::double precision,balance::double precision`, p.userID).Scan(&before, &after); err != nil {
				return nil, err
			}
			changed = append(changed, p.userID)
		} else {
			code, err := randomToken()
			if err != nil {
				return nil, err
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO user_affiliates(user_id,aff_code) VALUES($1,$2) ON CONFLICT(user_id) DO NOTHING`, p.userID, "QQ"+strings.ToUpper(code[:12])); err != nil {
				return nil, err
			}
			if err = tx.QueryRowContext(ctx, `UPDATE user_affiliates SET aff_quota=aff_quota+2,aff_history_quota=aff_history_quota+2,updated_at=NOW() WHERE user_id=$1 RETURNING (aff_quota-2)::double precision,aff_quota::double precision`, p.userID).Scan(&before, &after); err != nil {
				return nil, err
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO user_affiliate_ledger(user_id,action,amount,source_user_id) VALUES($1,'qq_activity',2,$2)`, p.userID, p.subjectUser); err != nil {
				return nil, err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE qq_activity_invitations SET status='paid',reason='',updated_at=NOW() WHERE invitee_user_id=$1 AND invitee_qq=$2`, p.subjectUser, p.subjectQQ); err != nil {
				return nil, err
			}
		}
		if _, err = tx.ExecContext(ctx, `UPDATE qq_activity_rewards SET status='paid',recipient_user_id=$1,paid_at=NOW(),balance_before=$2,balance_after=$3 WHERE id=$4`, p.userID, before, after, p.id); err != nil {
			return nil, err
		}
		// Payment notices belong to this newly paid reward, never to a binding
		// summary. Repeated commands cannot replay a historical reward notice.
		// An inviter may already have left; still announce the credited reward
		// in the invitee's activity group. A payment without a group is rejected.
		{
			var group string
			if err = tx.QueryRowContext(ctx, `SELECT group_id FROM qq_activity_groups g ORDER BY CASE WHEN EXISTS(SELECT 1 FROM qq_activity_members m WHERE m.group_id=g.group_id AND m.qq=$1 AND m.in_group AND NOT m.is_robot) THEN 0 WHEN EXISTS(SELECT 1 FROM qq_activity_invitations i WHERE i.group_id=g.group_id AND i.invitee_qq=$2) THEN 1 WHEN EXISTS(SELECT 1 FROM qq_activity_members m WHERE m.group_id=g.group_id AND m.qq=$2 AND NOT m.is_robot) THEN 2 ELSE 3 END,g.initialized_at,g.group_id LIMIT 1`, p.qq, p.subjectQQ).Scan(&group); err != nil {
				return nil, err
			}
			text := "2 coins 体验额度已到账，可在官网余额中查看。"
			if p.kind == "invitation" {
				text = "一笔符合条件的邀请已完成！2 coins 邀请余额已到账，可在官网「邀请奖励」查看。"
			}
			if err = enqueue(ctx, tx, fmt.Sprintf("reward:%d", p.id), group, p.qq, text); err != nil {
				return nil, err
			}
		}
	}
	return changed, nil
}

func (s *Store) invalidateUsers(ids []int64) {
	if s.invalidate == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	seen := map[int64]bool{}
	for _, id := range ids {
		if !seen[id] {
			s.invalidate(ctx, id)
			seen[id] = true
		}
	}
}
