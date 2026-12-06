package com.frostloom.market.edge.messaging;

import com.frostloom.market.security.PrincipalContext;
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
 * chain already verified — never from a query parameter or a frame. A
 * handshake with no principal is refused, because a socket that identifies
 * nobody cannot be delivered to and must not join a subject's session set.
 */
final class SubjectHandshakeInterceptor implements HandshakeInterceptor {

    @Override
    public boolean beforeHandshake(ServerHttpRequest request, ServerHttpResponse response,
            WebSocketHandler handler, Map<String, Object> attributes) {
        Authentication authentication = org.springframework.security.core.context
                .SecurityContextHolder.getContext().getAuthentication();
        if (authentication == null || !authentication.isAuthenticated()) {
            return false;
        }
        Object principal = authentication.getDetails() instanceof Map<?, ?> details
                ? details.get("principal")
                : null;
        if (!(principal instanceof PrincipalContext context)) {
            return false;
        }
        attributes.put("subjectId", context.subjectId());
        return true;
    }

    @Override
    public void afterHandshake(ServerHttpRequest request, ServerHttpResponse response,
            WebSocketHandler handler, Exception exception) {
        // Nothing to clean up: the attributes are dropped with the handshake.
    }
}
