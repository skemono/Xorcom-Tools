package pbx

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var reViciUser = regexp.MustCompile(`^[A-Za-z0-9_.-]{2,20}$`)

// ReadViciUserRights reads the rights of a ViciDial web user (never its password) over the Vici's SSH.
func ReadViciUserRights(ctx context.Context, v ViciProfile, sec ViciSecrets) (map[string]string, error) {
	user := v.Web.User
	if !reViciUser.MatchString(user) {
		return nil, errors.New("el usuario web del ViciDial no es válido: revíselo en el perfil")
	}
	var b strings.Builder
	sqlSectionDB(&b, "asterisk", "rights", viciRightsSQL(user))
	out, err := SSHExec(ctx, v.SSHTarget(), sec.SSH, sec.SSHKey, "bash -s", strings.NewReader(b.String()))
	if err != nil {
		return nil, fmt.Errorf("no se pudieron leer los permisos del usuario web: %w", err)
	}
	s, err := splitSections(out)
	if err != nil {
		return nil, err
	}
	if err := needSections(s, "del ViciDial", "rights"); err != nil {
		return nil, err
	}
	rows := parseBatch(s["rights"])
	if len(rows) != 1 {
		return nil, fmt.Errorf("el usuario web «%s» no existe en el ViciDial", user)
	}
	return rows[0], nil
}

// viciRightsSQL names the rights columns only: never pass or pass_hash. user is validated by the caller.
func viciRightsSQL(user string) string {
	return "SELECT active, user_level, vdc_agent_api_access, modify_users, delete_users, modify_lists, " +
		"modify_leads, modify_remoteagents, view_reports, modify_campaigns, delete_campaigns, delete_lists, delete_remote_agents, " +
		"ast_admin_access, modify_carriers, modify_dial_prefix, IFNULL(api_allowed_functions, '') AS api_allowed_functions " +
		"FROM vicidial_users WHERE user = '" + user + "';"
}
