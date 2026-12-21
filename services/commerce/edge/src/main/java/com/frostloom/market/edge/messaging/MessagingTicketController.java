package com.frostloom.market.edge.messaging;

import com.frostloom.market.security.PrincipalContext;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

/**
 * Issues a one-time WebSocket handshake ticket for the verified subject.
 *
 * <p>The HTTP call is authenticated by the regular JWT fence. The ticket exists
 * only because the browser WebSocket constructor cannot carry that bearer token;
 * it is short-lived and consumed by {@link SubjectHandshakeInterceptor}.
 */
@RestController
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@RequestMapping("/api/messaging")
public class MessagingTicketController {

    private final MessagingTicketService tickets;

    public MessagingTicketController(MessagingTicketService tickets) {
        this.tickets = tickets;
    }

    @PostMapping("/socket-ticket")
    public ResponseEntity<SocketTicketView> issue(PrincipalContext principal) {
        MessagingTicketService.Issued issued = tickets.issue(principal.subjectId());
        return ResponseEntity.ok(new SocketTicketView(issued.ticket(), issued.expiresAt().toString()));
    }

    /** A one-time ticket and its expiry. */
    public record SocketTicketView(String ticket, String expiresAt) {
    }
}
