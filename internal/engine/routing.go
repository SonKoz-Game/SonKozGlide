package engine

import (
	"fmt"
	"time"

	"github.com/SonKoz-Game/SonKozGlide/internal/router"
)

func ApplyRuleset(rulesYAML []byte) error {
	started := time.Now()
	rs, err := router.Compile(rulesYAML)
	if err != nil {
		appendEngineLog("routing: ruleset gecersiz: " + err.Error())
		return err
	}

	hosts := rs.HostlistProjection()
	setCaptureHosts(hosts)

	recordRulesetStats(rs.Version, rs.Counts.Domains, rs.PlatformNames, len(hosts), time.Since(started))
	appendEngineLog(fmt.Sprintf("routing: hostlist loaded version=%s domains=%d keywords=%d cidr=%d",
		rs.Version, rs.Counts.Domains, rs.Counts.Keywords, rs.Counts.CIDRs))
	return nil
}
