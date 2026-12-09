package com.frostloom.market.trade.web;

import com.frostloom.market.merchant.Actor;
import com.frostloom.market.security.PrincipalContext;
import com.frostloom.market.trade.fulfillment.FulfillmentQueueService;
import com.frostloom.market.trade.fulfillment.FulfillmentUnit;
import java.util.List;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

/**
 * The platform's fulfilment queue.
 *
 * <p>The worker retries a unit until its attempts run out; a FAILED unit is then
 * terminal and invisible. This is the screen that makes it visible, and the one
 * command that gives it another try. Both are the platform's: the role is read
 * from the verified principal, never from a body, and the service checks it
 * again — a controller-only check is one refactor away from being lost.
 *
 * <p>Every retry names the version the operator read, so two operators on the
 * same row cannot both revive it.
 */
@RestController
// Gated on both keys the service needs: Trade's own datasource for the queue
// read, and the core ledger connection for the audit store the retry writes
// to. A controller wired with only one of the two would fail the context on
// the other's missing bean. `@ConditionalOnBean` is not usable here: on a
// component-scanned controller it is evaluated before the configuration beans
// are registered, so it silently removes the endpoint even when the service
// exists.
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@org.springframework.context.annotation.Conditional(
        com.frostloom.market.trade.CouponLedgerConfigured.class)
@RequestMapping("/api/fulfillment")
public class FulfillmentController {

    private final FulfillmentQueueService queue;

    public FulfillmentController(FulfillmentQueueService queue) {
        this.queue = queue;
    }

    /**
     * The operator's backlog.
     *
     * <p>Without a state it is every unresolved unit — READY, EXECUTING,
     * RESULT_UNKNOWN and FAILED. Delivered and shipped units are results, not
     * work, and are left out.
     */
    @GetMapping("/queue")
    public ResponseEntity<List<UnitView>> queue(PrincipalContext principal,
            @RequestParam(required = false) String state,
            @RequestParam(defaultValue = "100") int limit) {
        return ResponseEntity.ok(queue.backlog(actor(principal), state, limit).stream()
                .map(UnitView::of).toList());
    }

    /** One unit, for a row an operator is looking at. */
    @GetMapping("/{taskId}")
    public ResponseEntity<UnitView> unit(PrincipalContext principal, @PathVariable long taskId) {
        return ResponseEntity.ok(UnitView.of(queue.unit(actor(principal), taskId)));
    }

    /**
     * Puts a unit back in the queue.
     *
     * <p>A unit that is already resolved or already running is a 409, not a
     * 200: the operator's screen is stale, and the recovery is to re-read it.
     */
    @PostMapping("/{taskId}/retry")
    public ResponseEntity<UnitView> retry(PrincipalContext principal, @PathVariable long taskId,
            @RequestBody RetryRequest request) {
        return ResponseEntity.ok(UnitView.of(
                queue.retry(actor(principal), taskId, request.expectedVersion())));
    }

    /**
     * The acting identity, derived from the verified token.
     *
     * <p>{@code platformOperator} comes from the realm roles and nowhere else.
     */
    private static Actor actor(PrincipalContext principal) {
        return new Actor(principal.subjectId(), principal.roleSet().contains("platform-operator")
                || principal.roleSet().contains("admin"));
    }

    /** A retry at the version the operator read. */
    public record RetryRequest(long expectedVersion) {
    }

    /**
     * A fulfilment unit as an operator sees it.
     *
     * <p>{@code retryable} is computed by the server so the page does not have
     * to re-implement the rule; a client that guessed it from the state string
     * would drift the moment a state is added.
     */
    public record UnitView(long taskId, long groupId, long orderId, long lineId, String kind,
            long quantity, long amountCents, String state, int attempts, long version,
            String nextRunAt, String leaseOwner, String leaseUntil, String lastError,
            String shipmentRef, boolean retryable) {

        static UnitView of(FulfillmentUnit unit) {
            return new UnitView(unit.taskId(), unit.groupId(), unit.orderId(), unit.lineId(),
                    unit.kind(), unit.quantity(), unit.amountCents(), unit.state(),
                    unit.attempts(), unit.version(),
                    unit.nextRunAt() == null ? null : unit.nextRunAt().toString(),
                    unit.leaseOwner(),
                    unit.leaseUntil() == null ? null : unit.leaseUntil().toString(),
                    unit.lastError(), unit.shipmentRef(), unit.retryable());
        }
    }
}
