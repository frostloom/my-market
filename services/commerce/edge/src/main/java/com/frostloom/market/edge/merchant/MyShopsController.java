package com.frostloom.market.edge.merchant;

import com.frostloom.market.merchant.ShopMembershipRepository;
import com.frostloom.market.security.PrincipalContext;
import java.util.List;
import java.util.Map;
import javax.sql.DataSource;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.ResponseEntity;
import org.springframework.jdbc.core.JdbcTemplate;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * The shops a merchant runs.
 *
 * <p>A merchant console opens by asking "which shops are mine?". Without this
 * read the page has to be handed a shop id out of band, which is not a console.
 * The answer comes from the membership table read per request — never from a
 * token — so revoking a member takes effect on the next call.
 *
 * <p>The shop's name and status are joined in here rather than added to the
 * membership record: the membership is an authority fact, while a name is a
 * label the console shows. A membership whose shop row is gone is skipped by
 * the repository, so a dangling grant is never offered.
 */
@RestController
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/me/shops")
public class MyShopsController {

    private final ShopMembershipRepository memberships;
    private final JdbcTemplate jdbc;

    public MyShopsController(ShopMembershipRepository memberships, DataSource dataSource) {
        this.memberships = memberships;
        this.jdbc = new JdbcTemplate(dataSource);
    }

    /** One shop the caller belongs to, with the role they hold in it. */
    public record ShopView(long shopId, String name, String status, String role) {
    }

    @GetMapping
    public ResponseEntity<List<ShopView>> mine(PrincipalContext principal) {
        return ResponseEntity.ok(shopsFor(principal.subjectId()));
    }

    /** Shops for one verified subject, shared with the login-context aggregate. */
    public List<ShopView> shopsFor(String subjectId) {
        return memberships.forSubject(subjectId).stream()
                .map(membership -> {
                    Map<String, Object> row = label(membership.shopId());
                    return new ShopView(membership.shopId(),
                            String.valueOf(row.getOrDefault("name", "")),
                            String.valueOf(row.getOrDefault("status", "ACTIVE")),
                            membership.role());
                })
                .toList();
    }

    /**
     * The shop's label, or empty when the row is gone.
     *
     * <p>Read one at a time: a merchant belongs to a handful of shops, and a
     * batched IN-clause would be more machinery than the list is worth.
     */
    private Map<String, Object> label(long shopId) {
        List<Map<String, Object>> rows = jdbc.queryForList(
                "SELECT name, status FROM shop WHERE id = ?", shopId);
        return rows.stream().findFirst().orElse(Map.of());
    }
}
