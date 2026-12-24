#include "desktopnotification.h"

#include "desktop.h"
#include "notificationtext.h"

#include <KNotification>

#include <QDBusConnection>
#include <QDBusMessage>
#include <QDBusPendingCallWatcher>
#include <QDBusPendingReply>
#include <QDesktopServices>
#include <QTimer>

using namespace Qt::StringLiterals;
using namespace std::chrono_literals;

namespace
{
// The names in the .notifyrc file.
QString eventId(DesktopNotification::Kind kind)
{
    switch (kind) {
    case DesktopNotification::Kind::ShutdownScheduled:
        return u"shutdownScheduled"_s;
    case DesktopNotification::Kind::CancelFailed:
        return u"cancelFailed"_s;
    case DesktopNotification::Kind::RestartFailed:
        return u"restartFailed"_s;
    case DesktopNotification::Kind::FromHomeAssistant:
        return u"homeAssistant"_s;
    case DesktopNotification::Kind::ScreenUnlocked:
        return u"screenUnlocked"_s;
    case DesktopNotification::Kind::AnswerFailed:
        return u"answerFailed"_s;
    }
    return {};
}
}

struct DesktopNotification::Private {
    Kind kind;
    QString title;
    QString text;
    Urgency urgency = Urgency::Normal;
    QString clickLabel;
    QStringList buttons;
    KNotification *shown = nullptr; // a child, null until it is sent
    bool closed = false;

    void send(DesktopNotification *notification, const QString &body);
    QString currentTitle() const;
};

void DesktopNotification::Private::send(DesktopNotification *notification, const QString &body)
{
    const bool critical = urgency == Urgency::Critical;
    shown = new KNotification(eventId(kind), critical ? KNotification::Persistent : KNotification::CloseOnTimeout,
                              notification);
    if (critical)
        shown->setUrgency(KNotification::CriticalUrgency);
    else if (urgency == Urgency::Low)
        shown->setUrgency(KNotification::LowUrgency);
    // Before 6.8, Plasma takes the buttons away from other notifications when they move to the history.
    if (kind == Kind::FromHomeAssistant && isDesktop("KDE"_L1))
        shown->setHint(u"resident"_s, true);

    QObject::connect(shown, &KNotification::closed, notification, [notification] {
        Q_EMIT notification->closed();
        notification->deleteLater();
    });
    if (!clickLabel.isEmpty())
        QObject::connect(shown->addDefaultAction(clickLabel), &KNotificationAction::activated, notification,
                         &DesktopNotification::clicked);
    // LXQt puts more than three actions, with the default one, into a list, which has no shortcuts.
    const bool mnemonics = isDesktop("LXQt"_L1) && buttons.size() < 3;
    for (int i = 0; i < buttons.size(); ++i)
        QObject::connect(shown->addAction(NotificationText::escapedLabel(buttons[i], mnemonics)),
                         &KNotificationAction::activated, notification, [notification, i] {
                             Q_EMIT notification->buttonClicked(i);
                         });

    shown->setTitle(currentTitle());
    shown->setText(body);
    shown->sendEvent();
}

// Servers don't look for markup in the title.
QString DesktopNotification::Private::currentTitle() const
{
    // The same failure again may stay a single notification.
    return kind == Kind::AnswerFailed ? title : NotificationText::distinctTitle(title);
}

void DesktopNotification::prepare()
{
}

bool DesktopNotification::updatesQuietly()
{
    // Plasma replaces the text in place. GNOME Shell would pop the notification up again each time, with a sound,
    // and lose a click on a button at that moment. Other desktops are unknown.
    return isDesktop("KDE"_L1);
}

DesktopNotification::DesktopNotification(Kind kind, const QString &title, const QString &text, QObject *parent)
    : QObject(parent)
    , d(std::make_unique<Private>())
{
    d->kind = kind;
    d->title = title;
    d->text = text;
}

DesktopNotification::~DesktopNotification() = default;

void DesktopNotification::setUrgency(Urgency urgency)
{
    d->urgency = urgency;
}

void DesktopNotification::setClickLabel(const QString &label)
{
    d->clickLabel = label;
}

void DesktopNotification::setButtons(const QStringList &labels)
{
    d->buttons = labels;
}

void DesktopNotification::show()
{
    if (d->kind != Kind::FromHomeAssistant) { // the others have no line breaks, so they need no question
        d->send(this, d->text.toHtmlEscaped());
        return;
    }
    // KNotification removes markup itself when the server doesn't know it, so the text depends on that.
    const QDBusMessage question =
        QDBusMessage::createMethodCall(u"org.freedesktop.Notifications"_s, u"/org/freedesktop/Notifications"_s,
                                       u"org.freedesktop.Notifications"_s, u"GetCapabilities"_s);
    auto *capabilities = new QDBusPendingCallWatcher(QDBusConnection::sessionBus().asyncCall(question), this);
    connect(capabilities, &QDBusPendingCallWatcher::finished, this, [this, capabilities] {
        capabilities->deleteLater();
        if (d->closed) // in the meantime
            return;
        const bool markup = QDBusPendingReply<QStringList>(*capabilities).value().contains(u"body-markup");
        d->send(this, NotificationText::escapedBody(d->text, markup));
    });
}

void DesktopNotification::update(const QString &text)
{
    if (!d->shown || d->text == text)
        return;
    d->text = text;
    d->shown->setTitle(d->currentTitle());
    d->shown->setText(text.toHtmlEscaped());
}

void DesktopNotification::close()
{
    if (!d->shown) {
        d->closed = true;
        deleteLater();
        return;
    }
    d->shown->close();
    // KNotification can't close it before the server has confirmed that it is shown.
    if (d->kind == Kind::FromHomeAssistant)
        QTimer::singleShot(1s, d->shown, &KNotification::close);
}

void DesktopNotification::openUrl(const QUrl &url) const
{
    // The browser inherits the token, without it Wayland doesn't let the page come to the front.
    qputenv("XDG_ACTIVATION_TOKEN", d->shown->xdgActivationToken().toUtf8());
    QDesktopServices::openUrl(url);
    qunsetenv("XDG_ACTIVATION_TOKEN");
}
