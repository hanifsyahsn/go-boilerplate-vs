-- One row per security alert rule and subject (an IP, a login key, a user id) that last alerted (decision 0029).
-- The securityalert worker claims a row before it sends: an upsert that only wins when the last alert is at
-- least one window old, so every replica can run the worker and a subject still alerts once per window. The
-- cleanup worker deletes rows older than the longest window (24 h).
CREATE TABLE security_alerts
(
    rule       varchar(64)  NOT NULL,
    subject    varchar(255) NOT NULL,
    alerted_at timestamptz  NOT NULL,
    PRIMARY KEY (rule, subject)
);

CREATE INDEX security_alerts_alerted_at_idx ON security_alerts (alerted_at);
