#pragma once

#include <QJsonObject>
#include <QNetworkAccessManager>
#include <QTimer>

#include <chrono>
#include <functional>

class QNetworkReply;

// The local API of ha-computer-linkd, see docs/api.md.
class AgentClient : public QObject
{
    Q_OBJECT

public:
    struct Reply {
        int status = 0; // HTTP status, 0 when the daemon didn't answer
        QJsonObject body;

        bool ok() const { return status >= 200 && status < 300; }
    };
    using Callback = std::function<void(const Reply &)>;
    static constexpr std::chrono::seconds RequestTimeout{10};

    explicit AgentClient(const QString &socketPath, std::chrono::milliseconds idleTimeout = std::chrono::seconds(45),
                         QObject *parent = nullptr);

    // Follows the event stream and reconnects by itself from now on.
    void connectToAgent();
    bool isConnected() const { return m_connected; }
    // The last known status, kept after a disconnect.
    const QJsonObject &status() const { return m_status; }
    // Invalid when no shutdown or restart is pending. After a disconnect the last known one counts until its time.
    QDateTime shutdownAt() const;
    // Whether the pending shutdown is a restart.
    bool isRestart() const { return m_status[u"shutdown"][u"type"].toString() == u"reboot"; }

    void loadSettings(const Callback &done, std::chrono::milliseconds timeout = RequestTimeout);
    void changeSettings(const QJsonObject &changes, const Callback &done);
    void pair(const QString &url, const QString &code, const Callback &done);
    void unpair(const Callback &done);
    void cancelShutdown(const Callback &done);

Q_SIGNALS:
    void changed();

private:
    QNetworkRequest makeRequest(const QString &path, std::chrono::milliseconds timeout) const;
    void send(const QByteArray &verb, const QString &path, const QByteArray &body, std::chrono::milliseconds timeout,
              const Callback &done);
    void readEvents();

    QNetworkAccessManager m_network;
    const QString m_socketPath;
    const std::chrono::milliseconds m_idleTimeout;
    QNetworkReply *m_events = nullptr;
    QTimer m_retry;
    QTimer m_shutdownPassed;
    QJsonObject m_status;
    bool m_connected = false;
};
