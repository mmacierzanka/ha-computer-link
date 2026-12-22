#include "tray.h"

#include "agentclient.h"
#include "texts.h"

#include <KNotification>

#include <QApplication>

using namespace Qt::StringLiterals;

Tray::Tray(AgentClient *client, QObject *parent)
    : QObject(parent)
    , m_client(client)
{
    m_cancel = m_menu.addAction(tr("&Cancel shutdown"), this, &Tray::cancelShutdown);
    m_menu.addSeparator();
    m_menu.addAction(tr("&Settings"), this, &Tray::settingsRequested);
    m_menu.addAction(tr("&Quit"), qApp, &QCoreApplication::quit);
    m_icon.setContextMenu(&m_menu);
    connect(&m_icon, &QSystemTrayIcon::activated, this, [this](QSystemTrayIcon::ActivationReason reason) {
        if (reason == QSystemTrayIcon::Trigger)
            Q_EMIT settingsRequested();
    });
    connect(client, &AgentClient::changed, this, &Tray::update);
    update();
    m_icon.show();
}

Tray::~Tray()
{
    if (m_notification)
        m_notification->close();
}

void Tray::update()
{
    const QDateTime at = m_client->shutdownAt();
    const bool connected = m_client->isConnected();
    QString icon = QStringLiteral(APP_ID "-offline-symbolic");
    QString state = tr("Service not running");
    if (connected && at.isValid()) {
        icon = QStringLiteral(APP_ID "-pending-symbolic");
        state = tr("Shutting down at %1").arg(Texts::shutdownTime(at));
    } else if (connected) {
        icon = QStringLiteral(APP_ID "-symbolic");
        state = tr("Ready");
    }
    // By name, so that the panel draws it in its own colors.
    m_icon.setIcon(QIcon::fromTheme(icon, QApplication::windowIcon()));
    m_icon.setToolTip(tr("HA PC Agent: %1").arg(state));
    m_cancel->setEnabled(connected && at.isValid());
    updateNotification();
}

void Tray::updateNotification()
{
    // Stays through a disconnect (the client keeps the last status): logind goes on counting down.
    const QDateTime at = m_client->shutdownAt();
    if (at == m_notifiedAt)
        return;
    m_notifiedAt = at;
    if (m_notification)
        m_notification->close();
    if (m_cancelFailed)
        m_cancelFailed->close();
    if (!at.isValid())
        return;

    m_notification = new KNotification(u"shutdownScheduled"_s, KNotification::Persistent);
    m_notification->setUrgency(KNotification::CriticalUrgency);
    m_notification->setTitle(tr("This computer is about to shut down"));
    m_notification->setText(tr("Shutdown at %1").arg(Texts::shutdownTime(at)));
    connect(m_notification->addAction(tr("Cancel")), &KNotificationAction::activated, this, &Tray::cancelShutdown);
    m_notification->sendEvent();
}

void Tray::cancelShutdown()
{
    m_client->cancelShutdown([this](const AgentClient::Reply &reply) {
        // Something else may have cancelled it in the meantime.
        if (reply.ok() || !m_client->shutdownAt().isValid())
            return;
        if (m_cancelFailed)
            m_cancelFailed->close();
        m_cancelFailed = new KNotification(u"cancelFailed"_s, KNotification::Persistent);
        m_cancelFailed->setUrgency(KNotification::CriticalUrgency);
        m_cancelFailed->setTitle(tr("Couldn't cancel the shutdown"));
        m_cancelFailed->setText(Texts::cancelFailed());
        m_cancelFailed->sendEvent();
    });
}
