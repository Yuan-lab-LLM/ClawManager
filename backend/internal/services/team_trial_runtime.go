package services

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"clawreef/internal/models"
	"clawreef/internal/services/k8s"
)

// BuildTrialTeamRuntime creates the same collaboration environment used for
// new Lite members. It binds restored IDs to the target's workspace and bus.
func BuildTrialTeamRuntime(team *models.Team, members []models.TeamMember, root, manager, redisURL, token string) (map[int]map[string]string, string, error) {
	planned := make([]plannedTeamMember, 0, len(members))
	for _, member := range members {
		if member.InstanceID == nil {
			return nil, "", fmt.Errorf("Team member has no restored instance")
		}
		planned = append(planned, restoredTeamMemberPlan(member))
	}
	shared := k8s.TeamSharedWorkspacePath(root, team.UserID, team.ID)
	roster, err := buildTeamRosterConfigWithSharedDir(team, planned, shared)
	if err != nil {
		return nil, "", err
	}
	instanceEnvs := make(map[int]map[string]string, len(members))
	for index, member := range planned {
		env := (&teamService{}).teamMemberEnv(team, member)
		env["CLAWMANAGER_TEAM_SHARED_DIR"] = shared
		env["CLAWMANAGER_TEAM_MANAGER_URL"] = manager
		env["CLAWMANAGER_TEAM_CONFIG_JSON"] = roster
		env[teamRedisURLSecretKey], env[teamTokenSecretKey] = redisURL, token
		delete(env, "CLAWMANAGER_BROWSER_PROXY_URL")
		delete(env, "CLAWMANAGER_TEAM_PREVIEW_ORIGIN")
		instanceEnvs[*members[index].InstanceID] = env
	}
	return instanceEnvs, roster, nil
}

func restoredTeamMemberPlan(member models.TeamMember) plannedTeamMember {
	return plannedTeamMember{
		Request:   CreateTeamMemberRequest{Description: member.Description},
		MemberKey: member.MemberKey, DisplayName: member.DisplayName, Role: member.Role,
		RuntimeType: member.RuntimeType, InstanceMode: InstanceModeLite, IsLeader: isTeamLeaderRole(member.Role),
	}
}

func PrepareTrialTeamMemberWorkspace(team *models.Team, member models.TeamMember, stagingPath, roster string) error {
	if member.InstanceID == nil || stagingPath == "" {
		return fmt.Errorf("Team member has no restored workspace")
	}
	instance := &models.Instance{
		ID: *member.InstanceID, UserID: team.UserID, Type: member.RuntimeType,
		InstanceMode: InstanceModeLite, WorkspacePath: &stagingPath,
	}
	return writeLiteTeamMemberIdentityOnLocalVolume(instance, team, restoredTeamMemberPlan(member), roster)
}

func CheckTrialTeamRedis(ctx context.Context, redisURL, namespace string, empty bool) error {
	u, err := url.Parse(redisURL)
	if err != nil || (u.Scheme != "redis" && u.Scheme != "rediss") {
		return fmt.Errorf("invalid target Team Redis endpoint")
	}
	if password, ok := u.User.Password(); !ok || password == "" {
		return fmt.Errorf("target Team Redis credentials are required")
	}
	host := strings.TrimSuffix(u.Hostname(), ".cluster.local")
	service, ok := strings.CutSuffix(host, "."+namespace+".svc")
	if !ok || service == "" || strings.Contains(service, ".") {
		return fmt.Errorf("Team Redis must be a target namespace service")
	}
	bus, err := newRedisBus(redisURL)
	if err != nil {
		return fmt.Errorf("invalid target Team Redis configuration")
	}
	if response, err := bus.do(ctx, "PING"); err != nil || response != "PONG" {
		return fmt.Errorf("target Team Redis unavailable")
	}
	if empty {
		if response, err := bus.do(ctx, "DBSIZE"); err != nil || response != int64(0) {
			return fmt.Errorf("target Team Redis database is not empty")
		}
	}
	return nil
}
