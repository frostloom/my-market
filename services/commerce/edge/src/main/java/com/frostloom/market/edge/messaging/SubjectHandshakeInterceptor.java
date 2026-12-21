package com.frostloom.market.edge.messaging;

import com.frostloom.market.security.PrincipalContext;
import java.net.URLDecoder;
import java.nio.charset.StandardCharsets;
import java.util.Map;
import org.springframework.http.server.ServerHttpRequest;
import org.springframework.http.server.ServerHttpResponse;
import org.springframework.security.core.Authentication;
import org.springframework.web.socket.WebSocketHandler;
import org.springframework.web.socket.server.HandshakeInterceptor;

/**
 * Puts the verified subject on the socket's attributes.
 *
 * <p>The subject comes from the authenticated principal the security filter
 * chain already verified, or from a one-time ticket issued to that principal by
 * {@link MessagingTicketController}. A raw query parameter is never trusted as
 * an identity: the browser handshake is admitted only when the ticket was
 * minted for a verified subject and has not expired.
 */
final class SubjectHandshakeInterceptor implements HandshakeInterceptor {

    private final MessagingTicketService tickets;

    SubjectHandshakeInterceptor() {
        this(null);
    }

    SubjectHandshakeInterceptor(MessagingTicketService tickets) {
        this.tickets = tickets;
    }

    @Override
    public boolean beforeHandshake(ServerHttpRequest request, ServerHttpResponse response,
            WebSocketHandler handler, Map<String, Object> attributes) {
        String subjectId = principalSubject();
        if (subjectId == null && request != null && tickets != null) {
            subjectId = tickets.consume(queryParameter(request, "ticket")).orElse(null);
        }
        if (subjectId == null) {
            return false;
        }
        attributes.put("subjectId", subjectId);
        return true;
    }

    private static String principalSubject() {
        Authentication authentication = org.springframework.security.core.context
                .SecurityContextHolder.getContext().getAuthentication();
        if (authentication == null || !authentication.isAuthenticated()) {
            return null;
        }
        Object principal = authentication.getDetails() instanceof Map<?, ?> details
                ? details.get("principal")
                : null;
        return principal instanceof PrincipalContext context ? context.subjectId() : null;
    }

    private static String queryParameter(ServerHttpRequest request, String name) {
        String query = request.getURI().getRawQuery();
        if (query == null || query.isEmpty()) {
            return null;
        }
        for (String pair : query.split("&")) {
            int separator = pair.indexOf('=');
            String key = separator >= 0 ? pair.substring(0, separator) : pair;
            if (name.equals(URLDecoder.decode(key, StandardCharsets.UTF_8))) {
                String raw = separator >= 0 ? pair.substring(separator + 1) : "";
                return URLDecoder.decode(raw, StandardCharsets.UTF_8);
            }
        }
        return null;
    }

    @Override
    public void afterHandshake(ServerHttpRequest request, ServerHttpResponse response,
            WebSocketHandler handler, Exception exception) {
        // Nothing to clean up: the attributes are dropped with the handshake.
    }
}
