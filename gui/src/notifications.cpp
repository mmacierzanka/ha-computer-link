#include "notifications.h"

#include "agentclient.h"
#include "desktopnotification.h"
#include "links.h"
#include "texts.h"

#include <QJsonArray>

using namespace Qt::StringLiterals;
using enum DesktopNotification::Kind;

namespace
{
void open(const QUrl &link, const DesktopNotification *clicked)
{
    if (!link.isEmpty())
        clicked->openUrl(link);
}
}

Notifications::Notifications(AgentClient *client, QObject *parent)
    : QObject(parent)
    , m_client(client)
{
    connect(client, &AgentClient::notificationReceived, this, &Notifications::show);
    connect(client, &AgentClient::notificationCleared, this, &Notifications::clear);
    connect(client, &AgentClient::unlocked, this, [this] {
        auto *unlocked = new DesktopNotification(ScreenUnlocked, tr("Screen unlocked"),
                                                 tr("Home Assistant has unlocked the screen."), this);
        unlocked->show();
    });
    client->followNotifications();
}

void Notifications::show(const QJsonObject &notification)
{
    const QString id = notification[u"id"].toString();
    const QString title = notification[u"title"].toString();
    // As a child it disappears from the screen together with this object.
    auto *shown = new DesktopNotification(FromHomeAssistant, title.isEmpty() ? tr("Home Assistant") : title,
                                          notification[u"message"].toString(), this);
    const QString urgency = notification[u"urgency"].toString();
    if (urgency == u"critical")
        shown->setUrgency(DesktopNotification::Urgency::Critical);
    else if (urgency == u"low")
        shown->setUrgency(DesktopNotification::Urgency::Low);
    m_shown[id] = shown;
    connect(shown, &DesktopNotification::closed, this, [this, id, shown] {
        if (m_shown.value(id) == shown)
            m_shown.remove(id);
    });

    // Also without a link, because a click would then start this program in GNOME and do nothing in Plasma.
    const QUrl link = webUrl(notification[u"link"].toString());
    shown->setClickLabel(link.isEmpty() ? tr("Close") : tr("Open link"));
    connect(shown, &DesktopNotification::clicked, this, [this, id, link, shown] {
        if (m_shown.value(id) != shown) // a second click
            return;
        open(link, shown);
        clear(id);
    });
    const QJsonArray buttons = notification[u"buttons"].toArray();
    QStringList labels;
    for (const QJsonValue &button : buttons)
        labels << button[u"title"].toString();
    shown->setButtons(labels);
    connect(shown, &DesktopNotification::buttonClicked, this, [this, id, notification, buttons, shown](int index) {
        if (m_shown.value(id) != shown) // a second click
            return;
        const QJsonValue button = buttons[index];
        open(webUrl(button[u"link"].toString()), shown);
        answer(notification, button[u"action"].toString());
    });
    shown->show();
}

void Notifications::clear(const QString &id)
{
    if (DesktopNotification *shown = m_shown.take(id))
        shown->close();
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
        auto *failed = new DesktopNotification(AnswerFailed, tr("Home Assistant didn't get your answer"),
                                               Texts::requestError(reply.status, reply.body), this);
        failed->show();
    });
}
