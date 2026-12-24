package com.frostloom.market.trade.web;

import com.frostloom.market.review.Review;
import com.frostloom.market.review.ReviewContent;
import com.frostloom.market.review.ReviewEntitlementService;
import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.social.JdbcCustomerSocialStore;
import com.frostloom.market.social.JdbcCustomerSocialStore.Profile;
import com.frostloom.market.social.JdbcCustomerSocialStore.Reply;
import com.frostloom.market.social.JdbcCustomerSocialStore.VoteCounts;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.NoSuchElementException;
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
 * Product reviews as the mobile and web storefronts read and interact with
 * them: published reviews for one product, verified-purchase submission,
 * like/dislike votes and threaded replies.
 *
 * <p>The reviewer identity always comes from the verified principal. Submit
 * resolves the delivered order line itself, so the verified-purchase badge is
 * a server fact.
 */
@RestController
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@org.springframework.context.annotation.Conditional(
        com.frostloom.market.trade.CouponLedgerConfigured.class)
@RequestMapping("/api")
public class ProductReviewController {

    private final ReviewEntitlementService reviews;
    private final JdbcCustomerSocialStore social;

    public ProductReviewController(ReviewEntitlementService reviews,
            JdbcCustomerSocialStore social) {
        this.reviews = reviews;
        this.social = social;
    }

    /** Published reviews for one product, newest first, with votes and replies. */
    @GetMapping("/catalog/products/{productId}/reviews")
    public ResponseEntity<ProductReviewPage> list(PrincipalContext principal,
            @PathVariable long productId,
            @RequestParam(required = false) Integer page,
            @RequestParam(required = false) Integer limit) {
        if (productId <= 0) {
            throw new IllegalArgumentException("productId must be positive");
        }
        int pageNo = page == null ? 1 : page;
        int pageSize = limit == null ? 20 : limit;
        if (pageNo < 1) {
            throw new IllegalArgumentException("page must be at least 1");
        }
        if (pageSize < 1 || pageSize > 50) {
            throw new IllegalArgumentException("limit must be between 1 and 50");
        }
        List<Review> all = reviews.publishedForProduct(productId);
        double average = all.stream().mapToInt(Review::rating).average().orElse(0.0);
        int from = Math.min((pageNo - 1) * pageSize, all.size());
        int to = Math.min(from + pageSize, all.size());
        List<Review> slice = all.subList(from, to);
        List<Long> reviewIds = slice.stream().map(Review::id).toList();
        Map<Long, VoteCounts> votes = social.voteCounts("REVIEW", reviewIds,
                principal.subjectId());
        Map<Long, List<Reply>> replies = social.repliesForReviews(reviewIds,
                principal.subjectId());
        Map<String, Profile> profiles = social.profiles(
                slice.stream().map(Review::subjectId).toList());
        List<ProductReviewView> views = new ArrayList<>();
        for (Review review : slice) {
            views.add(reviewView(productId, review, profiles.get(review.subjectId()),
                    votes.getOrDefault(review.id(), emptyVotes()),
                    replies.getOrDefault(review.id(), List.of())));
        }
        return ResponseEntity.ok(new ProductReviewPage(pageNo, pageSize, all.size(),
                Math.round(average * 10.0) / 10.0, views));
    }

    /** Submits a verified-purchase review for a product and publishes it. */
    @PostMapping("/catalog/products/{productId}/reviews")
    public ResponseEntity<ProductReviewView> submit(PrincipalContext principal,
            @PathVariable long productId, @RequestBody SubmitRequest request) {
        String operationId = request.operationId() == null || request.operationId().isBlank()
                ? "product-review:" + productId + ":" + principal.subjectId()
                : request.operationId();
        long reviewId = reviews.submitVerifiedProductReview(principal.subjectId(), productId,
                operationId, new ReviewContent(request.rating(), request.text(),
                        request.images() == null ? List.of() : request.images()));
        Review saved = reviews.find(reviewId)
                .orElseThrow(() -> new NoSuchElementException("no review " + reviewId));
        Profile profile = social.profile(saved.subjectId());
        return ResponseEntity.status(HttpStatus.CREATED).body(reviewView(productId, saved, profile,
                social.voteCountFor("REVIEW", saved.id(), principal.subjectId()),
                social.repliesFor(saved.id(), principal.subjectId())));
    }

    @PostMapping("/reviews/{reviewId}/like")
    public ResponseEntity<VoteView> likeReview(PrincipalContext principal,
            @PathVariable long reviewId) {
        return ResponseEntity.ok(VoteView.of(social.voteOnReview(reviewId,
                principal.subjectId(), "like")));
    }

    @PostMapping("/reviews/{reviewId}/unlike")
    public ResponseEntity<VoteView> unlikeReview(PrincipalContext principal,
            @PathVariable long reviewId) {
        return ResponseEntity.ok(VoteView.of(social.voteOnReview(reviewId,
                principal.subjectId(), null)));
    }

    @PostMapping("/reviews/{reviewId}/dislike")
    public ResponseEntity<VoteView> dislikeReview(PrincipalContext principal,
            @PathVariable long reviewId) {
        return ResponseEntity.ok(VoteView.of(social.voteOnReview(reviewId,
                principal.subjectId(), "dislike")));
    }

    @PostMapping("/reviews/{reviewId}/undislike")
    public ResponseEntity<VoteView> undislikeReview(PrincipalContext principal,
            @PathVariable long reviewId) {
        return ResponseEntity.ok(VoteView.of(social.voteOnReview(reviewId,
                principal.subjectId(), null)));
    }

    @PostMapping("/reviews/{reviewId}/replies")
    public ResponseEntity<ReplyView> reply(PrincipalContext principal,
            @PathVariable long reviewId, @RequestBody ReplyRequest request) {
        Reply reply = social.addReply(reviewId, request.parentReplyId(),
                principal.subjectId(), request.content());
        return ResponseEntity.status(HttpStatus.CREATED).body(ReplyView.of(reply));
    }

    @DeleteMapping("/reviews/replies/{replyId}")
    public ResponseEntity<Void> deleteReply(PrincipalContext principal,
            @PathVariable long replyId) {
        social.deleteReply(replyId, principal.subjectId());
        return ResponseEntity.noContent().build();
    }

    @PostMapping("/reviews/replies/{replyId}/like")
    public ResponseEntity<VoteView> likeReply(PrincipalContext principal,
            @PathVariable long replyId) {
        return ResponseEntity.ok(VoteView.of(social.voteOnReply(replyId,
                principal.subjectId(), "like")));
    }

    @PostMapping("/reviews/replies/{replyId}/unlike")
    public ResponseEntity<VoteView> unlikeReply(PrincipalContext principal,
            @PathVariable long replyId) {
        return ResponseEntity.ok(VoteView.of(social.voteOnReply(replyId,
                principal.subjectId(), null)));
    }

    @PostMapping("/reviews/replies/{replyId}/dislike")
    public ResponseEntity<VoteView> dislikeReply(PrincipalContext principal,
            @PathVariable long replyId) {
        return ResponseEntity.ok(VoteView.of(social.voteOnReply(replyId,
                principal.subjectId(), "dislike")));
    }

    @PostMapping("/reviews/replies/{replyId}/undislike")
    public ResponseEntity<VoteView> undislikeReply(PrincipalContext principal,
            @PathVariable long replyId) {
        return ResponseEntity.ok(VoteView.of(social.voteOnReply(replyId,
                principal.subjectId(), null)));
    }

    private static VoteCounts emptyVotes() {
        return new VoteCounts(0, 0, null);
    }

    private static ProductReviewView reviewView(long productId, Review review, Profile profile,
            VoteCounts votes, List<Reply> replies) {
        return new ProductReviewView(review.id(), productId,
                review.rating(), review.text(), review.subjectId(),
                JdbcCustomerSocialStore.label(profile),
                profile == null || profile.avatarUrl() == null ? "" : profile.avatarUrl(),
                review.verifiedPurchase(), review.status(), review.createdAt(),
                votes.likeCount(), votes.dislikeCount(), votes.userVote(),
                replies.stream().map(ReplyView::of).toList());
    }

    public record SubmitRequest(int rating, String text, String operationId,
            List<String> images) {
        public SubmitRequest {
            images = images == null ? List.of() : List.copyOf(images);
        }

        public SubmitRequest(int rating, String text, String operationId) {
            this(rating, text, operationId, List.of());
        }
    }

    public record ReplyRequest(String content, Long parentReplyId) {
    }

    public record ProductReviewPage(int page, int limit, long total, double averageRating,
            List<ProductReviewView> list) {
    }

    public record ProductReviewView(long id, long productId, int rating, String content,
            String authorId, String authorName, String authorAvatar, boolean verifiedPurchase,
            String status, String createdAt, long likes, long dislikes, String userVote,
            List<ReplyView> replies) {
    }

    public record ReplyView(long id, long reviewId, Long parentReplyId, String authorId,
            String authorName, String authorAvatar, String replyToId, String replyToName,
            String content, String createdAt, long likes, long dislikes, String userVote) {
        static ReplyView of(Reply reply) {
            return new ReplyView(reply.id(), reply.reviewId(), reply.parentReplyId(),
                    reply.authorId(), reply.authorName(), reply.authorAvatar(),
                    reply.replyToId(), reply.replyToName(), reply.content(), reply.createdAt(),
                    reply.votes().likeCount(), reply.votes().dislikeCount(),
                    reply.votes().userVote());
        }
    }

    public record VoteView(long likeCount, long dislikeCount, String userVote) {
        static VoteView of(VoteCounts counts) {
            return new VoteView(counts.likeCount(), counts.dislikeCount(), counts.userVote());
        }
    }
}
