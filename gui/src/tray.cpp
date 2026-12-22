#include "tray.h"

#include "agentclient.h"
#include "servicecontrol.h"
#include "texts.h"

#include <KNotification>

#include <QApplication>
#include <QCheckBox>
#include <QMessageBox>
#include <QPushButton>

using namespace Qt::StringLiterals;

namespace
{
// Not modal, because a modal dialog would keep the settings window from closing at logout.
QMessageBox *createDialog(QMessageBox::Icon icon, const QString &text, QMessageBox::StandardButton button)
{
    auto *dialog = new QMessageBox(icon, Tray::tr("Quit"), text, button);
    dialog->setAttribute(Qt::WA_DeleteOnClose);
    dialog->setModal(false);
    // The dialogs of some desktops don't follow later changes of the text and the checkbox.
    dialog->setOption(QMessageBox::Option::DontUseNativeDialog);
    return dialog;
}

void present(QWidget *dialog)
{
    // Another open dialog, e.g. of the settings window, blocks one that isn't its child.
    QWidget *modal = QApplication::activeModalWidget();
    if (dialog->parentWidget() != modal)
        dialog->setParent(modal, dialog->windowFlags());
    dialog->showNormal();
    dialog->raise();
    dialog->activateWindow();
}
}

Tray::Tray(AgentClient *client, ServiceControl *service, QObject *parent)
    : QObject(parent)
    , m_client(client)
    , m_service(service)
{
    m_cancel = m_menu.addAction(tr("&Cancel shutdown"), this, &Tray::cancelShutdown);
    m_menu.addSeparator();
    m_menu.addAction(tr("&Settings"), this, &Tray::settingsRequested);
    m_menu.addAction(tr("&Quit"), this, &Tray::quit);
    m_icon.setContextMenu(&m_menu);
    connect(&m_icon, &QSystemTrayIcon::activated, this, [this](QSystemTrayIcon::ActivationReason reason) {
        if (reason == QSystemTrayIcon::Trigger)
            Q_EMIT settingsRequested();
    });
    connect(client, &AgentClient::changed, this, &Tray::update);
    connect(client, &AgentClient::changed, this, &Tray::updateQuestion);
    connect(service, &ServiceControl::changed, this, &Tray::updateQuestion);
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

void Tray::quit()
{
    if (!m_service->info().inUse()) {
        QCoreApplication::quit();
        return;
    }
    if (!m_question) {
        m_question = createDialog(QMessageBox::Question, tr("Quit HA PC Agent?"), QMessageBox::Cancel);
        auto *disable = new QCheckBox(tr("Also &disable the service"));
        m_question->setCheckBox(disable);
        auto *quit = m_question->addButton(tr("&Quit"), QMessageBox::AcceptRole);
        m_question->setDefaultButton(quit);
        connect(quit, &QPushButton::clicked, this, [this, disable] {
            if (disable->isEnabled() && disable->isChecked())
                disableServiceAndQuit();
            else
                QCoreApplication::quit();
        });
        updateQuestion();
    }
    present(m_question);
}

void Tray::updateQuestion()
{
    if (!m_question)
        return;
    const ServiceInfo &service = m_service->info();
    const bool inUse = service.inUse();
    const bool stopped = service.activeState == u"inactive" || service.activeState == u"failed";
    const QDateTime at = m_client->shutdownAt();
    QString text;
    if (at.isValid() && m_client->isConnected())
        text = tr("The service stays on. This computer will still shut down at %1, unless you also disable the "
                  "service. The notification about it will disappear.")
                   .arg(Texts::shutdownTime(at));
    else if (at.isValid())
        text = tr("This computer will still shut down at %1. The notification about it will disappear.")
                   .arg(Texts::shutdownTime(at));
    else if (!inUse)
        text = tr("The service is disabled, so Home Assistant can't shut down this computer.");
    else if (stopped)
        text = tr("The service isn't running now, but it is still enabled and starts with the computer.");
    else
        text = tr("The service stays on. Home Assistant can still shut down this computer, but you won't see a "
                  "notification about it.");
    m_question->setInformativeText(text);
    m_question->checkBox()->setEnabled(inUse && !m_disabling);
}

void Tray::disableServiceAndQuit()
{
    m_disabling = true;
    m_service->disable([this](const QDBusError &error) {
        m_disabling = false;
        if (!error.isValid()) {
            QCoreApplication::quit();
            return;
        }
        updateQuestion();
        QMessageBox *dialog =
            createDialog(QMessageBox::Warning,
                         tr("HA PC Agent didn't quit, because the service couldn't be disabled."), QMessageBox::Ok);
        dialog->setInformativeText(error.message());
        present(dialog);
    });
}
