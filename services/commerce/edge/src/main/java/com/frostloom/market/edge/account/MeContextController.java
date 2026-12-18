package com.frostloom.market.edge.account;

import com.frostloom.market.edge.merchant.MyShopsController;
import com.frostloom.market.security.PrincipalContext;
import java.util.List;
import javax.sql.DataSource;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.ResponseEntity;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * One read after sign-in for entry selection: the verified roles, the shops
 * this subject runs, and the default AI workspace mapping.
 */
@RestController
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/me/context")
public class MeContextController {

    private final MyShopsController shops;
    private final JdbcTemplate jdbc;

    public MeContextController(MyShopsController shops, DataSource dataSource) {
        this.shops = shops;
        this.jdbc = new JdbcTemplate(dataSource);
    }

    @GetMapping
    public ResponseEntity<ContextView> context(PrincipalContext principal) {
        Long defaultWorkspace = jdbc.query(
                "SELECT workspace_id FROM ai_workspace_membership"
                        + " WHERE subject_id = ? AND is_default = TRUE ORDER BY workspace_id",
                (rs, rowNum) -> rs.getLong("workspace_id"), principal.subjectId())
                .stream().findFirst().orElse(null);
        List<String> roles = principal.roleSet().stream().sorted().toList();
        return ResponseEntity.ok(new ContextView(principal.subjectId(), roles,
                shops.shopsFor(principal.subjectId()), defaultWorkspace));
    }

    public record ContextView(String subjectId, List<String> roles,
            List<MyShopsController.ShopView> shops, Long defaultWorkspaceId) {
    }
}
