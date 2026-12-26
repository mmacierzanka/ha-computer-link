#include "agentclient.h"

#include "agentnetwork.h"
#include "serviceinfo.h"

#include <QDateTime>
#include <QJsonDocument>
#include <QNetworkAccessManager>
#include <QNetworkProxy>
#include <QNetworkReply>

using namespace Qt::StringLiterals;
using namespace std::chrono_literals;

namespace
{
constexpr auto RetryDelay = 2s;
// The daemon keeps the request open while the user types the password.
constexpr auto AdministratorTimeout = 10min;
}

AgentClient::AgentClient(const QString &socketPath, std::chrono::milliseconds idleTimeout, QObject *parent)
    : QObject(parent)
    , m_network(createAgentNetwork(this))
    , m_socketPath(socketPath)
    , m_idleTimeout(idleTimeout)
{
    m_network->setProxy(QNetworkProxy::NoProxy);
    m_retry.setSingleShot(true);
    m_retry.setInterval(RetryDelay);
    connect(&m_retry, &QTimer::timeout, this, &AgentClient::connectToAgent);
    m_notificationsRetry.setSingleShot(true);
    m_notificationsRetry.setInterval(RetryDelay);
    connect(&m_notificationsRetry, &QTimer::timeout, this, &AgentClient::openNotifications);
    m_shutdownPassed.setSingleShot(true);
    connect(&m_shutdownPassed, &QTimer::timeout, this, &AgentClient::changed);
}

QNetworkRequest AgentClient::makeRequest(const QString &path, std::chrono::milliseconds timeout) const
{
    QNetworkRequest request(QUrl(u"unix+http://localhost"_s + path));
    request.setAttribute(QNetworkRequest::FullLocalServerNameAttribute, m_socketPath);
    // Without this, Qt keeps the connections that failed and stops sending requests after six of them.
    request.setAttribute(QNetworkRequest::ConnectionCacheExpiryTimeoutSecondsAttribute, 0);
    request.setTransferTimeout(timeout);
    return request;
}

void AgentClient::connectToAgent()
{
    if (m_events)
        return;
    m_retry.stop();
    m_events = m_network->get(makeRequest(u"/v1/events"_s, m_idleTimeout));
    connect(m_events, &QNetworkReply::readyRead, this, &AgentClient::readEvents);
    connect(m_events, &QNetworkReply::finished, this, [this] {
        m_events->deleteLater();
        m_events = nullptr;
        m_retry.start();
        if (m_connected) {
            m_connected = false;
            if (const QDateTime at = shutdownAt(); at.isValid())
                m_shutdownPassed.start(std::chrono::milliseconds(QDateTime::currentDateTimeUtc().msecsTo(at)) + 1s);
            Q_EMIT changed();
        }
    });
}

void AgentClient::readEvents()
{
    // The daemon sends only `status` events, each with its data on a single line.
    while (m_events && m_events->canReadLine()) {
        const QByteArray line = m_events->readLine();
        if (!line.startsWith("data:"))
            continue;
        const QJsonObject status = QJsonDocument::fromJson(line.sliced(5)).object();
        if (status.isEmpty())
            continue;
        m_status = status;
        if (!m_connected && m_followsNotifications)
            openNotifications();
        m_connected = true;
        Q_EMIT changed();
    }
}

void AgentClient::followNotifications()
{
    m_followsNotifications = true;
    if (m_connected)
        openNotifications();
}

void AgentClient::openNotifications()
{
    if (m_notifications)
        return;
    m_notificationsRetry.stop();
    m_notificationEvent.clear();
    m_notifications = m_network->get(makeRequest(u"/v1/notifications"_s, m_idleTimeout));
    connect(m_notifications, &QNetworkReply::readyRead, this, &AgentClient::readNotifications);
    connect(m_notifications, &QNetworkReply::finished, this, [this] {
        const int status = m_notifications->attribute(QNetworkRequest::HttpStatusCodeAttribute).toInt();
        m_notifications->deleteLater();
        m_notifications = nullptr;
        // A daemon older than 0.5.0 answers 404. A newer one, like one that comes back, first breaks the other stream,
        // and its reconnect opens this one too.
        if (m_connected && status != 404)
            m_notificationsRetry.start();
    });
}

void AgentClient::readNotifications()
{
    while (m_notifications && m_notifications->canReadLine()) {
        const QByteArray line = m_notifications->readLine().trimmed();
        if (line.isEmpty())
            m_notificationEvent.clear();
        else if (line.startsWith("event:"))
            m_notificationEvent = line.sliced(6).trimmed();
        if (!line.startsWith("data:"))
            continue;
        if (m_notificationEvent == "unlocked") {
            Q_EMIT unlocked();
            continue;
        }
        const QJsonObject data = QJsonDocument::fromJson(line.sliced(5)).object();
        const QString id = data[u"id"].toString();
        if (id.isEmpty())
            continue;
        if (m_notificationEvent == "notification")
            Q_EMIT notificationReceived(data);
        else if (m_notificationEvent == "clear")
            Q_EMIT notificationCleared(id);
    }
}

QDateTime AgentClient::shutdownAt() const
{
    const QDateTime at = QDateTime::fromString(m_status[u"shutdown"][u"at"].toString(), Qt::ISODate);
    // The service itself carries out a restart into another system, see docs/protocol.md.
    const bool endsWithService = ServiceInfo::HoldsCountdown || m_status[u"shutdown"][u"system"].isString();
    if (!m_connected && (endsWithService || at < QDateTime::currentDateTimeUtc()))
        return {};
    return at;
}

void AgentClient::send(const QByteArray &verb, const QString &path, const QByteArray &body,
                       std::chrono::milliseconds timeout, const Callback &done, bool admin)
{
    QNetworkRequest request = makeRequest(path, timeout);
    if (admin)
        request.setAttribute(AdminRequestAttribute, true);
    if (!body.isEmpty())
        request.setHeader(QNetworkRequest::ContentTypeHeader, u"application/json"_s);
    QNetworkReply *reply = m_network->sendCustomRequest(request, verb, body);
    connect(reply, &QNetworkReply::finished, this, [reply, done] {
        reply->deleteLater();
        done({reply->attribute(QNetworkRequest::HttpStatusCodeAttribute).toInt(),
              QJsonDocument::fromJson(reply->readAll()).object()});
    });
}

void AgentClient::loadSystems(const Callback &done)
{
    send("GET", u"/v1/systems"_s, {}, RequestTimeout, done);
}

void AgentClient::loadSettings(const Callback &done, std::chrono::milliseconds timeout)
{
    send("GET", u"/v1/settings"_s, {}, timeout, done);
}

void AgentClient::changeSettings(const QJsonObject &changes, const Callback &done)
{
    send("PATCH", u"/v1/settings"_s, QJsonDocument(changes).toJson(QJsonDocument::Compact), AdministratorTimeout,
         [this, done](const Reply &reply) {
             if (reply.ok())
                 Q_EMIT settingsChanged(reply.body);
             done(reply);
         },
         true);
}

void AgentClient::pair(const QString &url, const QString &code, const Callback &done)
{
    const QJsonObject body{{u"url"_s, url}, {u"code"_s, code}};
    send("POST", u"/v1/pairing"_s, QJsonDocument(body).toJson(QJsonDocument::Compact), AdministratorTimeout, done,
         true);
}

void AgentClient::unpair(const Callback &done)
{
    send("DELETE", u"/v1/pairing"_s, {}, AdministratorTimeout, done, true);
}

void AgentClient::cancelShutdown(const Callback &done)
{
    send("DELETE", u"/v1/shutdown"_s, {}, RequestTimeout, done);
}

void AgentClient::restartInto(const QString &agentId, const Callback &done)
{
    const QJsonObject body{{u"agent_id"_s, agentId}};
    send("POST", u"/v1/restart-into"_s, QJsonDocument(body).toJson(QJsonDocument::Compact), RequestTimeout, done);
}

void AgentClient::answerNotification(const QString &id, const QString &action, const Callback &done)
{
    const QJsonObject body{{u"id"_s, id}, {u"action"_s, action}};
    send("POST", u"/v1/notifications/action"_s, QJsonDocument(body).toJson(QJsonDocument::Compact), RequestTimeout,
         done);
}
