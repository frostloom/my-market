package com.frostloom.market.trade.web;

import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.social.JdbcCustomerSocialStore;
import com.frostloom.market.social.JdbcCustomerSocialStore.Follow;
import com.frostloom.market.social.JdbcCustomerSocialStore.FollowStats;
import com.frostloom.market.social.JdbcCustomerSocialStore.Footprint;
import java.util.List;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.DeleteMapping;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

/**
 * The signed-in customer's follows and browsing footprints.
 *
 * <p>Every route scopes to the verified principal; target display names are
 * labels only and never grant access.
 */
@RestController
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@org.springframework.context.annotation.Conditional(
        com.frostloom.market.trade.CouponLedgerConfigured.class)
@RequestMapping("/api/me")
public class CustomerSocialController {

    private final JdbcCustomerSocialStore social;

    public CustomerSocialController(JdbcCustomerSocialStore social) {
        this.social = social;
    }

    @GetMapping("/follows")
    public ResponseEntity<List<FollowView>> following(PrincipalContext principal) {
        return ResponseEntity.ok(social.following(principal.subjectId()).stream()
                .map(FollowView::of).toList());
    }

    @GetMapping("/followers")
    public ResponseEntity<List<FollowView>> followers(PrincipalContext principal) {
        return ResponseEntity.ok(social.followers(principal.subjectId()).stream()
                .map(FollowView::of).toList());
    }

    @PostMapping("/follows/{targetSubjectId}")
    public ResponseEntity<FollowView> follow(PrincipalContext principal,
            @PathVariable String targetSubjectId,
            @RequestBody(required = false) FollowRequest request) {
        Follow follow = social.follow(principal.subjectId(), targetSubjectId,
                request == null ? null : request.displayName());
        return ResponseEntity.status(HttpStatus.CREATED).body(FollowView.of(follow));
    }

    @DeleteMapping("/follows/{targetSubjectId}")
    public ResponseEntity<Void> unfollow(PrincipalContext principal,
            @PathVariable String targetSubjectId) {
        social.unfollow(principal.subjectId(), targetSubjectId);
        return ResponseEntity.noContent().build();
    }

    @GetMapping("/follows/{targetSubjectId}/status")
    public ResponseEntity<FollowStatusView> status(PrincipalContext principal,
            @PathVariable String targetSubjectId) {
        return ResponseEntity.ok(new FollowStatusView(
                social.isFollowing(principal.subjectId(), targetSubjectId)));
    }

    @GetMapping("/follow-stats")
    public ResponseEntity<FollowStatsView> stats(PrincipalContext principal) {
        FollowStats stats = social.followStats(principal.subjectId());
        return ResponseEntity.ok(new FollowStatsView(stats.following(), stats.followers()));
    }

    @GetMapping("/footprints")
    public ResponseEntity<List<FootprintView>> footprints(PrincipalContext principal,
            @RequestParam(required = false) Integer limit) {
        int bounded = limit == null ? 100 : limit;
        return ResponseEntity.ok(social.footprints(principal.subjectId(), bounded).stream()
                .map(FootprintView::of).toList());
    }

    @PostMapping("/footprints/{productId}")
    public ResponseEntity<FootprintView> recordFootprint(PrincipalContext principal,
            @PathVariable long productId) {
        return ResponseEntity.ok(FootprintView.of(
                social.recordFootprint(principal.subjectId(), productId)));
    }

    @DeleteMapping("/footprints/{productId}")
    public ResponseEntity<Void> removeFootprint(PrincipalContext principal,
            @PathVariable long productId) {
        social.removeFootprint(principal.subjectId(), productId);
        return ResponseEntity.noContent().build();
    }

    @DeleteMapping("/footprints")
    public ResponseEntity<Void> clearFootprints(PrincipalContext principal) {
        social.clearFootprints(principal.subjectId());
        return ResponseEntity.noContent().build();
    }

    public record FollowRequest(String displayName) {
    }

    public record FollowView(String subjectId, String displayName, String followedAt) {
        static FollowView of(Follow follow) {
            return new FollowView(follow.subjectId(), follow.displayName(),
                    follow.followedAt());
        }
    }

    public record FollowStatusView(boolean following) {
    }

    public record FollowStatsView(long following, long followers) {
    }

    public record FootprintView(long productId, int viewCount, String viewedAt) {
        static FootprintView of(Footprint footprint) {
            return new FootprintView(footprint.productId(), footprint.viewCount(),
                    footprint.viewedAt());
        }
    }
}
