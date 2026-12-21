package com.frostloom.market.edge.messaging;

import com.frostloom.market.governance.AuditTrail;
import com.frostloom.market.governance.JdbcReportStore;
import com.frostloom.market.analytics.AnalyticsFactOutbox;
import com.frostloom.market.analytics.AnalyticsOutboxConfiguration;
import com.frostloom.market.messaging.AttachmentScope;
import com.frostloom.market.messaging.ConversationContextPort;
import com.frostloom.market.messaging.ConversationRepository;
import com.frostloom.market.messaging.DurableMessageService;
import com.frostloom.market.messaging.JdbcMessagingStore;
import com.frostloom.market.messaging.MessageRepository;
import com.frostloom.market.messaging.ReadCursorRepository;
import com.frostloom.market.messaging.RealtimeDelivery;
import com.frostloom.market.messaging.ShopContactDirectory;
import javax.sql.DataSource;
import org.springframework.boot.autoconfigure.condition.ConditionalOnBean;
import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.context.annotation.Import;
import org.springframework.scheduling.annotation.EnableScheduling;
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
@EnableScheduling
@Import(AnalyticsOutboxConfiguration.class)
public class MessagingConfiguration implements WebSocketConfigurer {

    private final MessagingSocketHandler socketHandler;
    private final MessagingTicketService handshakeTickets;

    public MessagingConfiguration(DataSource dataSource) {
        this.handshakeTickets = new MessagingTicketService(new JdbcMessagingTicketStore(dataSource));
        this.socketHandler = new MessagingSocketHandler(new JdbcMessagingRealtimeEventStore(dataSource));
    }

    @Bean
    public MessagingTicketService messagingTicketService() {
        return handshakeTickets;
    }

    @Bean
    @ConditionalOnBean(DataSource.class)
    public JdbcMessagingStore messagingStore(DataSource dataSource, AnalyticsFactOutbox facts) {
        return new JdbcMessagingStore(dataSource, facts);
    }

    @Bean
    public MessagingSocketHandler messagingSocketHandler() {
        return socketHandler;
    }

    @Bean
    public MessagingRealtimeRelay messagingRealtimeRelay(MessagingSocketHandler handler) {
        return new MessagingRealtimeRelay(handler);
    }

    /**
     * The attachment scope: a reference must name this conversation.
     *
     * <p>An attachment is authorized per conversation, so a reference to
     * another thread's file is not merely unreadable — it cannot be sent.
     */
    @Bean
    public AttachmentScope attachmentScope() {
        return (conversationId, ref) -> ref.startsWith("att:" + conversationId + ":");
    }

    /**
     * The shop's members, as the people a buyer may talk to.
     *
     * <p>Read from the membership authority every shop-level right uses, and
     * read again at open — a member removed since the draft must not be
     * admitted to the participant snapshot.
     */
    @Bean
    public ShopContactDirectory shopContactDirectory(DataSource dataSource) {
        return new JdbcShopContactDirectory(dataSource);
    }

    /**
     * The context a conversation is about, as values.
     *
     * <p>An order, a product or an after-sale case is identified by one id and
     * its buyer and shop; each is a read of one table, never a join across
     * authorities.
     */
    @Bean
    public ConversationContextPort conversationContextPort(DataSource dataSource) {
        return new JdbcConversationContextPort(dataSource);
    }

    /**
     * The messaging service, over the ports.
     *
     * <p>Declared on the ports rather than the JDBC adapters so a test can
     * supply its own. The parameter names match the bean names Spring falls
     * back to when a type has more than one candidate: the messaging store also
     * implements {@code ConversationRepository}, {@code MessageRepository} and
     * {@code ReadCursorRepository}, and the governance store also implements
     * {@code AuditTrail}, so a second candidate of either would make the
     * injection ambiguous without the names.
     *
     * <p>The socket handler is injected as itself, not as the delivery port:
     * it is the one transport this release has, and a second one would be a
     * bean of {@link RealtimeDelivery} that this method then had to choose
     * between. The service still depends on the port.
     */
    @Bean
    @ConditionalOnBean({JdbcMessagingStore.class, JdbcReportStore.class})
    public DurableMessageService durableMessageService(
            ConversationRepository conversations, MessageRepository messages,
            ReadCursorRepository cursors, MessagingSocketHandler delivery,
            AttachmentScope attachments, ShopContactDirectory contacts,
            AuditTrail audit, ConversationContextPort contexts) {
        return new DurableMessageService(conversations, messages, delivery, attachments,
                contacts, cursors, audit, contexts);
    }

    @Override
    public void registerWebSocketHandlers(WebSocketHandlerRegistry registry) {
        // The handshake interceptor resolves the verified principal before the
        // handler is created; a socket with no subject is refused there.
        registry.addHandler(socketHandler, "/api/messaging/socket")
                .addInterceptors(new SubjectHandshakeInterceptor(handshakeTickets))
                .setAllowedOriginPatterns("*");
    }
}
