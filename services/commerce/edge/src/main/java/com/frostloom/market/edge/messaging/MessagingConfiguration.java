package com.frostloom.market.edge.messaging;

import com.frostloom.market.governance.AuditTrail;
import com.frostloom.market.governance.JdbcReportStore;
import com.frostloom.market.messaging.AttachmentScope;
import com.frostloom.market.messaging.ConversationRepository;
import com.frostloom.market.messaging.DurableMessageService;
import com.frostloom.market.messaging.JdbcMessagingStore;
import com.frostloom.market.messaging.MessageRepository;
import com.frostloom.market.messaging.ReadCursorRepository;
import com.frostloom.market.messaging.ShopContactDirectory;
import java.util.List;
import javax.sql.DataSource;
import org.springframework.boot.autoconfigure.condition.ConditionalOnBean;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.web.socket.config.annotation.EnableWebSocket;
import org.springframework.web.socket.config.annotation.WebSocketConfigurer;
import org.springframework.web.socket.config.annotation.WebSocketHandlerRegistry;

/**
 * Wires reviews and messaging into the Edge context.
 *
 * <p>The services are plain classes in commerce-core; the stores are JDBC
 * adapters and the socket is this module's. Everything here is conditional on
 * a datasource, so a context without one still boots and its readiness probe
 * can say why.
 *
 * <p>Reviews are not wired here: the entitlement needs Trade's delivered-line
 * fact, and cross-schema joins are forbidden. That adapter arrives with the
 * review HTTP surface; the service and its store are already in commerce-core
 * and tested against a real MySQL.
 */
@Configuration
@ConditionalOnProperty(prefix = "spring.datasource", name = "url")
@EnableWebSocket
public class MessagingConfiguration implements WebSocketConfigurer {

    private final MessagingSocketHandler socketHandler = new MessagingSocketHandler();

    @Bean
    @ConditionalOnBean(DataSource.class)
    public JdbcMessagingStore messagingStore(DataSource dataSource) {
        return new JdbcMessagingStore(dataSource);
    }

    @Bean
    @ConditionalOnBean(DataSource.class)
    public JdbcReportStore reportStore(DataSource dataSource) {
        return new JdbcReportStore(dataSource);
    }

    @Bean
    public MessagingSocketHandler messagingSocketHandler() {
        return socketHandler;
    }

    @Bean
    @ConditionalOnBean({JdbcMessagingStore.class, JdbcReportStore.class})
    public DurableMessageService durableMessageService(JdbcMessagingStore messaging,
            JdbcReportStore governance, MessagingSocketHandler socketHandler) {
        ConversationRepository conversations = messaging;
        MessageRepository messages = messaging;
        ReadCursorRepository cursors = messaging;
        AttachmentScope attachments = (conversationId, ref) -> ref.startsWith("att:" + conversationId + ":");
        // The shop's contact directory is shop data owned by the merchant
        // module; this release has no directory table, so the shop's members
        // are resolved from membership by the controller before send. Until
        // then a draft's participants are just its initiator, which is what a
        // draft is.
        ShopContactDirectory contacts = shopId -> List.of();
        AuditTrail audit = governance;
        return new DurableMessageService(conversations, messages, socketHandler, attachments,
                contacts, cursors, audit);
    }

    @Override
    public void registerWebSocketHandlers(WebSocketHandlerRegistry registry) {
        // The handshake interceptor resolves the verified principal before the
        // handler is created; a socket with no subject is refused there.
        registry.addHandler(socketHandler, "/api/messaging/socket")
                .addInterceptors(new SubjectHandshakeInterceptor())
                .setAllowedOriginPatterns("*");
    }
}
