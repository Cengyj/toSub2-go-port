package sub2api

import "context"

// AuthorizationGateError is an explicit preflight refusal, never an uncertain
// remote mutation. Its public message is selected from a closed vocabulary.
type AuthorizationGateError struct {
	Reason string
}

func (e *AuthorizationGateError) Error() string {
	switch e.Reason {
	case "inventory_binding":
		return "本条授权可能更新同工作区内的库存账号，请在凭证管理中查看该账号的上传记录"
	case "inventory_grant":
		return "本条授权已由凭证库存管理，请在凭证管理中查看该凭证的状态和上传记录"
	case "inventory_busy":
		return "凭证库存正在处理相关操作，请稍后再同步"
	case "inventory_storage":
		return "无法读取或保存本条授权的库存记录，请检查本地数据目录后再同步"
	case "degraded":
		return "模型检测未达到配置阈值，已按策略停止上传；已保存授权仍保留"
	case "failed":
		return "模型检测失败或结果无法确认，已按策略停止上传；已保存授权仍保留"
	case "busy":
		return "模型检测或账号操作尚未结束，已停止后续上传"
	case "settings":
		return "模型检测策略暂不可读取，已停止后续上传，请先核实服务配置"
	case "identity":
		return "上传授权与当前账号身份不一致，已停止后续上传"
	case "authorization_expired":
		return "当前授权已过期，历史模型检测结果不能用于放行，已停止后续上传"
	case "authorization_changed":
		return "授权文件已变化、尚未提交或正在恢复，已停止后续上传；请刷新后核实"
	case "persistence":
		return "模型检测结果未能安全保存，已停止后续上传"
	default:
		return "上传前模型检测尚未通过，已停止后续同步授权"
	}
}

func (c *Client) checkAuthorizationSync(ctx context.Context, account map[string]any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.cfg.BeforeAuthorizationSync != nil {
		if err := c.cfg.BeforeAuthorizationSync(ctx, account); err != nil {
			return err
		}
	}
	return ctx.Err()
}

const ProjectMarkerField = "tosub2_upload_marker"

func (c *Client) beginGrantTransfer(ctx context.Context, account, outgoingExtra map[string]any, remoteID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.cfg.BeforeGrantTransfer != nil {
		if err := c.cfg.BeforeGrantTransfer(ctx, account); err != nil {
			return err
		}
	}
	if c.cfg.ProjectUploadMarker != nil {
		marker, err := c.cfg.ProjectUploadMarker(ctx, account, remoteID)
		if err != nil {
			return err
		}
		// Source files and remote extras can carry fields copied from another
		// installation. Only the marker issued for this transfer may survive.
		delete(outgoingExtra, ProjectMarkerField)
		if marker != "" {
			outgoingExtra[ProjectMarkerField] = marker
		}
	}
	return nil
}
