#include "tray.h"

#include "agentclient.h"
#include "links.h"
#include "servicecontrol.h"
#include "texts.h"
#include "trayicon.h"

#include <QApplication>
#include <QCheckBox>
#include <QDesktopServices>
#include <QJsonArray>
#include <QMessageBox>
#include <QPainter>
#include <QPushButton>
#include <QSet>

using namespace Qt::StringLiterals;
using namespace std::chrono_literals;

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

// Drawn here, because a themed icon can't change every second. The panel gets it as pixels.
QIcon countdownIcon(qint64 seconds, qint64 total)
{
    // The color of the panel is unknown, but it is usually as dark as the windows. The brighter orange is hard to see
    // on a light panel, the other one has a contrast of at least 3:1 with both.
    const bool dark = QApplication::palette().color(QPalette::Window).lightness() < 128;
    const QColor color(dark ? 0xf67400 : 0xd95f00);
    const QString text = Texts::shortCountdown(seconds);
    QIcon icon;
    // What panels ask for at common screen scales, so that they don't have to resize it. Qt doesn't send larger ones.
    for (const int size : {16, 22, 24, 28, 32, 33, 36, 39, 44, 48, 64}) {
        QPixmap pixmap(size, size);
        pixmap.fill(Qt::transparent);
        QPainter painter(&pixmap);
        painter.setRenderHint(QPainter::Antialiasing);
        painter.translate(size / 2.0, size / 2.0);
        painter.scale(size / 22.0, size / 22.0);

        const QRectF ring(-9, -9, 18, 18);
        painter.setOpacity(0.3);
        painter.setPen(QPen(color, 2));
        painter.drawEllipse(ring);
        painter.setOpacity(1);
        painter.setPen(QPen(color, 2, Qt::SolidLine, Qt::FlatCap));
        // In 1/16 of a degree. What is left goes clockwise from 12 o'clock, like on a kitchen timer.
        painter.drawArc(ring, 90 * 16, -int(360 * 16 * qMin(seconds, total) / total));

        QFont font = QApplication::font();
        font.setPixelSize(10);
        font.setBold(true);
        painter.setFont(font);
        const double width = QFontMetricsF(font).horizontalAdvance(text);
        const double fit = qMin(1.0, 13 / width);
        painter.scale(fit, fit);
        painter.drawText(QPointF(-width / 2, 3.6), text); // digits are about 7.2 high
        painter.end();
        icon.addPixmap(pixmap);
    }
    return icon;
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
    m_openPage = m_menu.addAction(tr("&Open Home Assistant"), this, &Tray::openPage);
    m_switchMenu = m_menu.addMenu(tr("S&witch system"));
    m_switchMenu->menuAction()->setVisible(false);
    m_cancel = m_menu.addAction(QString(), this, &Tray::cancelShutdown); // update() gives it a text
    m_menu.addSeparator();
    m_menu.addAction(tr("&Settings"), this, &Tray::settingsRequested);
    m_menu.addAction(tr("&Quit"), this, &Tray::quit);
    m_icon = std::make_unique<TrayIcon>(&m_menu, this);
    connect(m_icon.get(), &TrayIcon::activated, this, &Tray::openPage);
    connect(m_icon.get(), &TrayIcon::menuAboutToShow, this, &Tray::refreshSwitchMenu);
    m_grace.setSingleShot(true);
    connect(&m_grace, &QTimer::timeout, this, [this] { m_icon->setRelevant(true); });
    connect(client, &AgentClient::changed, this, &Tray::update);
    connect(client, &AgentClient::changed, this, &Tray::updateRestartError);
    connect(client, &AgentClient::changed, this, &Tray::updateQuestion);
    connect(client, &AgentClient::settingsChanged, this, [this](const QJsonObject &settings) {
        ++m_settingsGeneration;
        m_bootEntries = settings[u"boot_entries"].toObject();
        updateSwitchMenu();
        refreshSystems();
    });
    m_clock.setSingleShot(true);
    m_clock.setTimerType(Qt::PreciseTimer);
    connect(&m_clock, &QTimer::timeout, this, &Tray::update);
    connect(service, &ServiceControl::changed, this, &Tray::updateQuestion);
    update();
    m_icon->show();
}

Tray::~Tray()
{
    if (m_notification)
        m_notification->close();
}

QUrl Tray::page() const
{
    return m_client->isConnected() ? webUrl(m_client->status()[u"home_assistant"][u"url"].toString()) : QUrl();
}

void Tray::openPage()
{
    const QUrl url = page();
    if (url.isEmpty() || !QDesktopServices::openUrl(url))
        Q_EMIT settingsRequested();
}

void Tray::update()
{
    const QDateTime now = QDateTime::currentDateTimeUtc();
    updateNotification(now);
    m_clock.stop();
    const QDateTime at = m_client->shutdownAt();
    const bool restart = m_client->isRestart();
    const QString system = Texts::shortName(m_client->restartsInto());
    const bool connected = m_client->isConnected();
    QIcon icon;
    QString state;
    if (connected && at.isValid()) {
        const qint64 left = qMax(0, now.msecsTo(at));
        icon = countdownIcon(left / 1000, m_total);
        state = Texts::countdown(at, now, restart, system);
        updateNotice(Texts::shutdownNotice(at, left / 1000, restart, system));
        if (left > 0)
            m_clock.start(left % 1000 + 1); // when the number of seconds changes
    } else {
        icon = TrayIcon::stateIcon(connected);
        const QJsonObject homeAssistant = m_client->status()[u"home_assistant"].toObject();
        // Only the tooltip follows the connection to Home Assistant. The icon would flicker at each short interruption.
        if (!connected)
            state = tr("Service not running");
        else if (!homeAssistant[u"url"].isString())
            state = tr("Not paired with Home Assistant");
        else if (homeAssistant[u"state"].toString() == u"connected")
            state = tr("Connected to Home Assistant");
        else
            state = tr("Not connected to Home Assistant");
        updateNotice(Texts::shutdownNotice(at, restart, system));
    }
    m_icon->setIcon(icon);
    m_icon->setToolTip(tr("HA Computer Link: %1").arg(state));
    updateRelevance();
    if (!system.isEmpty())
        m_cancel->setText(tr("&Cancel restart into %1").arg(QString(system).replace(u'&', u"&&"_s)));
    else
        m_cancel->setText(restart ? tr("&Cancel restart") : tr("&Cancel shutdown"));
    m_cancel->setEnabled(connected && at.isValid());
    m_openPage->setEnabled(!page().isEmpty());

    const QString haState = connected ? m_client->status()[u"home_assistant"][u"state"].toString() : QString();
    const bool justConnected = connected && !m_wasConnected;
    const bool haStateChanged = connected && m_wasConnected && haState != m_homeAssistantState;
    m_wasConnected = connected;
    if (connected)
        m_homeAssistantState = haState;
    if (justConnected || haStateChanged)
        refreshSwitchMenu();
    updateSwitchMenu();
}

void Tray::updateRelevance()
{
    const QJsonObject homeAssistant = m_client->status()[u"home_assistant"].toObject();
    const bool connected = m_client->isConnected();
    if (m_client->shutdownAt().isValid() || (connected && !homeAssistant[u"url"].isString())) {
        m_grace.stop();
        m_icon->setRelevant(true);
    } else if (connected && homeAssistant[u"state"].toString() == u"connected") {
        m_grace.stop();
        m_icon->setRelevant(false);
    } else {
        // Longer than a restart of Home Assistant or, for the service, of its package takes. Until then the icon stays
        // as it is.
        const auto grace = connected ? 60s : 5s;
        if (!m_grace.isActive() || m_grace.intervalAsDuration() != grace)
            m_grace.start(grace);
    }
}

void Tray::updateNotification(const QDateTime &now)
{
    // Where the system counts down, this stays through a disconnect: the client keeps the last status.
    const QDateTime at = m_client->shutdownAt();
    const bool restart = m_client->isRestart();
    const QString system = Texts::shortName(m_client->restartsInto());
    if (at == m_notifiedAt && restart == m_notifiedRestart && system == m_notifiedSystem)
        return;
    const qint64 left = qMax(0, now.msecsTo(at));
    if (at != m_notifiedAt)
        m_total = qMax(1, left / 1000);
    m_notifiedAt = at;
    m_notifiedRestart = restart;
    m_notifiedSystem = system;
    ++m_countdown;
    if (m_notification)
        m_notification->close();
    m_notification.clear();
    if (m_cancelFailed)
        m_cancelFailed->close();
    if (!at.isValid())
        return;
    // The daemon rounds the time up to a whole second and it takes a while to get here, so the delay from the
    // settings can't be told exactly from what is left. It may also have nothing to do with this shutdown.
    const auto done = [this, at, restart, system, left, countdown = m_countdown](const AgentClient::Reply &reply) {
        if (countdown != m_countdown)
            return;
        const QString key = !system.isEmpty() ? u"restart_into_delay_seconds"_s
                          : restart           ? u"restart_delay_seconds"_s
                                              : u"shutdown_delay_seconds"_s;
        const qint64 delay = reply.body.contains(key) ? reply.body[key].toInt()
                                                      : reply.body[u"shutdown_delay_seconds"].toInt();
        notify(at, qAbs(left - delay * 1000) <= 1000 ? delay : qRound64(left / 1000.0), restart, system);
        update(); // the connection may be gone since then
    };
    m_client->loadSettings(done, 500ms); // the notification matters more than the exact number
}

void Tray::notify(const QDateTime &at, qint64 seconds, bool restart, const QString &system)
{
    QString title = restart ? tr("This computer is about to restart") : tr("This computer is about to shut down");
    if (!system.isEmpty())
        title = tr("This computer is about to restart into %1").arg(system);
    m_notification = new DesktopNotification(DesktopNotification::Kind::ShutdownScheduled, title,
                                             Texts::shutdownNotice(at, seconds, restart, system));
    m_notification->setUrgency(DesktopNotification::Urgency::Critical);
    m_notification->setButtons({tr("Cancel")});
    connect(m_notification, &DesktopNotification::buttonClicked, this, &Tray::cancelShutdown);
    m_notification->show();
}

void Tray::updateRestartError()
{
    const QJsonValue error = m_client->status()[u"restart_into_error"];
    const bool isNews = std::exchange(m_restartErrorNews, m_client->isConnected() && !error.isObject());
    if (!m_client->isConnected())
        return;
    if (!error.isObject()) {
        if (m_restartFailed)
            m_restartFailed->close();
    } else if (isNews) {
        m_restartFailed = new DesktopNotification(
            DesktopNotification::Kind::RestartFailed,
            tr("The computer didn't restart into %1").arg(Texts::shortName(error[u"system"].toString())),
            Texts::restartError(error.toObject()), this);
        m_restartFailed->show();
    }
}

void Tray::updateNotice(const QString &text)
{
    if (m_notification && m_notificationCountsDown)
        m_notification->update(text);
}

void Tray::refreshSwitchMenu()
{
    if (!m_client->isConnected() || m_client->operatingSystem().isEmpty()) {
        updateSwitchMenu();
        return;
    }
    const int generation = ++m_settingsGeneration;
    m_client->loadSettings([this, generation](const AgentClient::Reply &reply) {
        if (generation != m_settingsGeneration || !reply.ok())
            return;
        m_bootEntries = reply.body[u"boot_entries"].toObject();
        updateSwitchMenu();
    });
    refreshSystems();
}

void Tray::refreshSystems()
{
    if (!m_client->isConnected() || m_client->operatingSystem().isEmpty()) {
        updateSwitchMenu();
        return;
    }
    const int generation = ++m_systemsGeneration;
    m_client->loadSystems([this, generation](const AgentClient::Reply &reply) {
        if (generation != m_systemsGeneration)
            return;
        if (reply.ok())
            m_systemsAnswer = reply.body;
        else if (reply.status == 404)
            m_systemsAnswer = {};
        updateSwitchMenu();
    });
}

void Tray::updateSwitchMenu()
{
    const QString os = m_client->operatingSystem();
    QSet<QString> existingEntries;
    const QJsonArray entries = m_systemsAnswer[u"boot_entries"].toArray();
    for (const QJsonValue &entry : entries) {
        if (const QString id = entry[u"id"].toString(); !id.isEmpty())
            existingEntries.insert(id);
    }
    QList<SwitchTarget> targets;
    const QJsonArray systems = m_systemsAnswer[u"systems"].toArray();
    for (const QJsonValue &system : systems) {
        const QString agentId = system[u"agent_id"].toString();
        const QString chosen = std::as_const(m_bootEntries)[agentId].toString();
        if (!agentId.isEmpty() && !chosen.isEmpty() && existingEntries.contains(chosen))
            targets << SwitchTarget{agentId, system[u"name"].toString(), system[u"current"].toBool()};
    }
    if (os.isEmpty() || targets.isEmpty()) {
        m_switchMenu->menuAction()->setVisible(false);
        if (!m_shownOs.isEmpty() || !m_shownTargets.isEmpty()) {
            m_switchMenu->clear();
            m_shownOs.clear();
            m_shownTargets.clear();
        }
        return;
    }
    if (os != m_shownOs || targets != m_shownTargets) {
        m_switchMenu->clear();
        QAction *current = m_switchMenu->addAction(Texts::shortName(os).replace(u'&', u"&&"_s));
        current->setCheckable(true);
        current->setChecked(true);
        current->setEnabled(false);
        for (const SwitchTarget &target : std::as_const(targets)) {
            if (target.current) {
                current->setEnabled(true);
                connect(current, &QAction::triggered, this, [this, current, id = target.agentId, os] {
                    current->setChecked(true); // the click has removed the check mark
                    restartInto(id, os);
                });
                continue;
            }
            const QString label = target.name.isEmpty() ? tr("Another system") : target.name;
            m_switchMenu->addAction(Texts::shortName(label).replace(u'&', u"&&"_s), this,
                                    [this, id = target.agentId, label] { restartInto(id, label); });
        }
        m_shownOs = os;
        m_shownTargets = targets;
    }
    m_switchMenu->menuAction()->setVisible(true);
    m_switchMenu->menuAction()->setEnabled(m_client->isConnected());
}

void Tray::restartInto(const QString &agentId, const QString &name)
{
    m_client->restartInto(agentId, [this, name](const AgentClient::Reply &reply) {
        if (reply.ok())
            return;
        if (m_restartFailed)
            m_restartFailed->close();
        const QJsonObject error = reply.body[u"error"].toObject();
        const QString code = error[u"code"].toString();
        QString text;
        if (reply.status == 0 && reply.body.isEmpty())
            text = Texts::requestError(reply.status, reply.body);
        else if (reply.status == 403)
            text = Texts::restartNotAuthorized();
        else if (code == u"no_boot_entry" || code == u"blocked")
            text = Texts::restartError(error);
        else
            text = Texts::requestError(reply.status, reply.body);
        m_restartFailed = new DesktopNotification(DesktopNotification::Kind::RestartFailed,
                                                  tr("Couldn't restart into %1").arg(Texts::shortName(name)),
                                                  text, this);
        m_restartFailed->show();
        if (code == u"no_boot_entry")
            refreshSwitchMenu();
    });
}

void Tray::cancelShutdown()
{
    m_client->cancelShutdown([this](const AgentClient::Reply &reply) {
        // Something else may have cancelled it in the meantime.
        if (reply.ok() || !m_client->shutdownAt().isValid())
            return;
        if (m_cancelFailed)
            m_cancelFailed->close();
        m_cancelFailed = new DesktopNotification(DesktopNotification::Kind::CancelFailed,
                                                 tr("Couldn't cancel the countdown"), Texts::cancelError(reply.status));
        m_cancelFailed->setUrgency(DesktopNotification::Urgency::Critical);
        m_cancelFailed->show();
    });
}

void Tray::quit()
{
    if (!m_service->info().inUse()) {
        QCoreApplication::quit();
        return;
    }
    if (!m_question) {
        m_question = createDialog(QMessageBox::Question, tr("Quit HA Computer Link?"), QMessageBox::Cancel);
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
    const QDateTime at = m_client->shutdownAt();
    const bool restart = m_client->isRestart();
    QString text;
    if (at.isValid() && m_client->isConnected())
        text = (restart ? tr("The service stays on. This computer will still restart at %1, unless you also disable "
                             "the service. The notification about it will disappear.")
                        : tr("The service stays on. This computer will still shut down at %1, unless you also disable "
                             "the service. The notification about it will disappear."))
                   .arg(Texts::shutdownTime(at));
    else if (at.isValid())
        text = (restart ? tr("This computer will still restart at %1. The notification about it will disappear.")
                        : tr("This computer will still shut down at %1. The notification about it will disappear."))
                   .arg(Texts::shutdownTime(at));
    else if (!inUse)
        text = tr("The service is disabled, so Home Assistant can't shut down or restart this computer.");
    else if (service.stopped())
        text = tr("The service isn't running now, but it is still enabled and starts with the computer.");
    else
        text = tr("The service stays on. Home Assistant can still shut down or restart this computer, but you won't "
                  "see any notifications.");
    m_question->setInformativeText(text);
    m_question->checkBox()->setEnabled(inUse && !m_disabling);
}

void Tray::disableServiceAndQuit()
{
    m_disabling = true;
    m_service->disable([this](const ServiceResult &result) {
        m_disabling = false;
        if (result.outcome == ServiceResult::Done) {
            QCoreApplication::quit();
            return;
        }
        updateQuestion();
        QMessageBox *dialog =
            createDialog(QMessageBox::Warning,
                         tr("HA Computer Link didn't quit, because the service couldn't be disabled."),
                         QMessageBox::Ok);
        dialog->setInformativeText(result.message);
        present(dialog);
    });
}
