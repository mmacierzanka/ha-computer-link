#pragma once

#include <QJsonObject>
#include <QTimer>

#include <chrono>
#include <functional>

class QNetworkAccessManager;
class QNetworkReply;
class QNetworkRequest;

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
    // From now on also follows the notifications from Home Assistant. Only for a program that shows them, because Home
    // Assistant is told that somebody does.
    void followNotifications();
    bool isConnected() const { return m_connected; }
    // The last known status, kept after a disconnect.
    const QJsonObject &status() const { return m_status; }
    // Invalid when no shutdown or restart is pending. After a disconnect the last known one counts until its time, unless
    // the countdown ends with the service.
    QDateTime shutdownAt() const;
    // Whether the pending shutdown is a restart.
    bool isRestart() const
    {
        return shutdownAt().isValid() && m_status[u"shutdown"][u"type"].toString() == u"reboot";
    }

    // The name of this operating system, empty on a service older than 0.6.1.
    QString operatingSystem() const { return m_status[u"os"].toString(); }
    // The name of the other system that the pending restart goes into, empty for any other restart or shutdown.
    QString restartsInto() const
    {
        return isRestart() ? m_status[u"shutdown"][u"system"].toString() : QString();
    }

    void loadSystems(const Callback &done);
    void loadSettings(const Callback &done, std::chrono::milliseconds timeout = RequestTimeout);
    void changeSettings(const QJsonObject &changes, const Callback &done);
    void pair(const QString &url, const QString &code, const Callback &done);
    void unpair(const Callback &done);
    void cancelShutdown(const Callback &done);
    void restartInto(const QString &agentId, const Callback &done);
    void answerNotification(const QString &id, const QString &action, const Callback &done);

Q_SIGNALS:
    void changed();
    void settingsChanged(const QJsonObject &settings);
    void notificationReceived(const QJsonObject &notification);
    void notificationCleared(const QString &id);
    // Home Assistant has unlocked the session of this user.
    void unlocked();

private:
    QNetworkRequest makeRequest(const QString &path, std::chrono::milliseconds timeout) const;
    void send(const QByteArray &verb, const QString &path, const QByteArray &body, std::chrono::milliseconds timeout,
              const Callback &done, bool admin = false);
    void readEvents();
    void openNotifications();
    void readNotifications();

    QNetworkAccessManager *const m_network;
    const QString m_socketPath;
    const std::chrono::milliseconds m_idleTimeout;
    QNetworkReply *m_events = nullptr;
    QTimer m_retry;
    QNetworkReply *m_notifications = nullptr;
    QTimer m_notificationsRetry;
    QByteArray m_notificationEvent; // the type of the event that is being read
    bool m_followsNotifications = false;
    QTimer m_shutdownPassed;
    QJsonObject m_status;
    bool m_connected = false;
};
