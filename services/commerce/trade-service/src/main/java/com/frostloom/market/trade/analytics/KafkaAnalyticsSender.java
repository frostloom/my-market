package com.frostloom.market.trade.analytics;

import java.time.Duration;
import java.util.Properties;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.TimeoutException;
import org.apache.kafka.clients.producer.KafkaProducer;
import org.apache.kafka.clients.producer.ProducerConfig;
import org.apache.kafka.clients.producer.ProducerRecord;
import org.apache.kafka.clients.producer.RecordMetadata;
import org.apache.kafka.common.serialization.StringSerializer;

/**
 * Kafka producer for the analytics fact topics.
 *
 * <p>The producer connects lazily so a broker outage does not stop Trade from
 * taking orders; outbox rows remain PENDING until the broker acknowledges.
 * Message keys are the binding's partition key and values are the complete
 * shared-envelope JSON.
 */
public final class KafkaAnalyticsSender implements AnalyticsFactSender, AutoCloseable {

    private final Properties properties;
    private volatile KafkaProducer<String, String> producer;

    public KafkaAnalyticsSender(String brokers) {
        if (brokers == null || brokers.isBlank()) {
            throw new IllegalArgumentException("analytics Kafka brokers must not be blank");
        }
        this.properties = new Properties();
        properties.put(ProducerConfig.BOOTSTRAP_SERVERS_CONFIG, brokers);
        properties.put(ProducerConfig.KEY_SERIALIZER_CLASS_CONFIG, StringSerializer.class.getName());
        properties.put(ProducerConfig.VALUE_SERIALIZER_CLASS_CONFIG, StringSerializer.class.getName());
        properties.put(ProducerConfig.ACKS_CONFIG, "all");
        properties.put(ProducerConfig.ENABLE_IDEMPOTENCE_CONFIG, "true");
        properties.put(ProducerConfig.MAX_BLOCK_MS_CONFIG, "5000");
        properties.put(ProducerConfig.REQUEST_TIMEOUT_MS_CONFIG, "5000");
        properties.put(ProducerConfig.DELIVERY_TIMEOUT_MS_CONFIG, "10000");
    }

    @Override
    public void send(AnalyticsOutboxRow row) throws AnalyticsSendException {
        try {
            RecordMetadata metadata = producer().send(new ProducerRecord<>(
                    row.topic(), row.partitionKey(), row.envelopeJson()))
                    .get(10, TimeUnit.SECONDS);
            if (metadata == null) {
                throw new AnalyticsSendException("Kafka returned no acknowledgement", null);
            }
        } catch (InterruptedException interrupted) {
            Thread.currentThread().interrupt();
            throw new AnalyticsSendException("interrupted while sending analytics fact", interrupted);
        } catch (TimeoutException timeout) {
            throw new AnalyticsSendException("analytics fact send timed out", timeout);
        } catch (Exception failed) {
            throw new AnalyticsSendException("analytics fact send failed: " + failed.getMessage(),
                    failed);
        }
    }

    private KafkaProducer<String, String> producer() {
        KafkaProducer<String, String> current = producer;
        if (current != null) {
            return current;
        }
        synchronized (this) {
            current = producer;
            if (current == null) {
                current = new KafkaProducer<>(properties);
                producer = current;
            }
            return current;
        }
    }

    @Override
    public void close() {
        KafkaProducer<String, String> current = producer;
        if (current != null) {
            producer = null;
            current.close(Duration.ofSeconds(5));
        }
    }
}
