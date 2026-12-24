#include "notifications.h"

#include "agentclient.h"
#include "links.h"
#include "linux/desktop.h"
#include "linux/notificationtext.h"
#include "texts.h"

#include <KNotification>

#include <QDBusConnection>
#include <QDBusMessage>
#include <QDBusPendingCallWatcher>
#include <QDBusPendingReply>
#include <QDesktopServices>
#include <QJsonArray>
#include <QTimer>

using namespace Qt::StringLiterals;
using namespace std::chrono_literals;

namespace
{
void open(const QUrl &link, const KNotification *clicked)
{
    if (link.isEmpty())
        return;
    // The browser inherits the token, without it Wayland doesn't let the page come to the front.
    qputenv("XDG_ACTIVATION_TOKEN", clicked->xdgActivationToken().toUtf8());
    QDesktopServices::openUrl(link);
    qunsetenv("XDG_ACTIVATION_TOKEN");
}
}

Notifications::Notifications(AgentClient *client, QObject *parent)
    : QObject(parent)
    , m_client(client)
{
    connect(client, &AgentClient::notificationReceived, this, &Notifications::show);
    connect(client, &AgentClient::notificationCleared, this, &Notifications::clear);
    connect(client, &AgentClient::unlocked, this, [this] {
        auto *unlocked = new KNotification(u"screenUnlocked"_s, KNotification::CloseOnTimeout, this);
        unlocked->setTitle(NotificationText::distinctTitle(tr("Screen unlocked")));
        unlocked->setText(tr("Home Assistant has unlocked the screen."));
        unlocked->sendEvent();
    });
    client->followNotifications();
}

void Notifications::show(const QJsonObject &notification)
{
    const QString id = notification[u"id"].toString();
    const QString urgency = notification[u"urgency"].toString();
    const bool critical = urgency == u"critical";
    // As a child it disappears from the screen together with this object.
    auto *shown = new KNotification(u"homeAssistant"_s,
                                    critical ? KNotification::Persistent : KNotification::CloseOnTimeout, this);
    if (critical)
        shown->setUrgency(KNotification::CriticalUrgency);
    else if (urgency == u"low")
        shown->setUrgency(KNotification::LowUrgency);
    m_shown[id] = shown;
    connect(shown, &KNotification::closed, this, [this, id, shown] {
        if (m_shown.value(id) == shown)
            m_shown.remove(id);
    });
    // Before 6.8, Plasma takes the buttons away from other notifications when they move to the history.
    if (isDesktop("KDE"_L1))
        shown->setHint(u"resident"_s, true);

    // Also without a link, because a click would then start this program in GNOME and do nothing in Plasma.
    const QUrl link = webUrl(notification[u"link"].toString());
    connect(shown->addDefaultAction(link.isEmpty() ? tr("Close") : tr("Open link")), &KNotificationAction::activated,
            this, [this, id, link, shown] {
                if (m_shown.value(id) != shown) // a second click
                    return;
                open(link, shown);
                clear(id);
            });
    const QJsonArray buttons = notification[u"buttons"].toArray();
    // LXQt puts more than three actions, with the default one, into a list, which has no shortcuts.
    const bool mnemonics = isDesktop("LXQt"_L1) && buttons.size() < 3;
    for (const QJsonValue &button : buttons) {
        const QString label = NotificationText::escapedLabel(button[u"title"].toString(), mnemonics);
        connect(shown->addAction(label), &KNotificationAction::activated, this, [this, notification, button, shown] {
            if (m_shown.value(notification[u"id"].toString()) != shown) // a second click
                return;
            open(webUrl(button[u"link"].toString()), shown);
            answer(notification, button[u"action"].toString());
        });
    }

    // KNotification removes markup itself when the server doesn't know it, so the text depends on that.
    const QDBusMessage question =
        QDBusMessage::createMethodCall(u"org.freedesktop.Notifications"_s, u"/org/freedesktop/Notifications"_s,
                                       u"org.freedesktop.Notifications"_s, u"GetCapabilities"_s);
    auto *capabilities = new QDBusPendingCallWatcher(QDBusConnection::sessionBus().asyncCall(question), shown);
    connect(capabilities, &QDBusPendingCallWatcher::finished, this, [this, id, notification, shown, capabilities] {
        capabilities->deleteLater();
        if (m_shown.value(id) != shown) { // cleared in the meantime
            shown->deleteLater();
            return;
        }
        // Servers don't look for markup in the title.
        const QString title = notification[u"title"].toString();
        shown->setTitle(NotificationText::distinctTitle(title.isEmpty() ? tr("Home Assistant") : title));
        const bool markup = QDBusPendingReply<QStringList>(*capabilities).value().contains(u"body-markup");
        shown->setText(NotificationText::escapedBody(notification[u"message"].toString(), markup));
        shown->sendEvent();
    });
}

void Notifications::clear(const QString &id)
{
    KNotification *shown = m_shown.take(id);
    if (!shown)
        return;
    shown->close();
    // KNotification can't close it before the server has confirmed that it is shown.
    QTimer::singleShot(1s, shown, &KNotification::close);
}

void Notifications::answer(const QJsonObject &notification, const QString &action)
{
    const QString id = notification[u"id"].toString();
    clear(id);
    m_shown[id] = nullptr;
    m_client->answerNotification(id, action, [this, id, notification](const AgentClient::Reply &reply) {
        const bool cleared = !m_shown.contains(id);
        m_shown.remove(id);
        if (reply.ok())
            return;
        if (reply.body[u"error"][u"code"].toString() == u"not_connected" && !cleared)
            show(notification); // it can still be answered
        auto *failed = new KNotification(u"answerFailed"_s, KNotification::CloseOnTimeout, this);
        failed->setTitle(tr("Home Assistant didn't get your answer"));
        failed->setText(Texts::requestError(reply.status, reply.body).toHtmlEscaped());
        failed->sendEvent();
    });
}
