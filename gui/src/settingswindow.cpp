#include "settingswindow.h"

#include "agentclient.h"

#include <QAccessible>
#include <QApplication>
#include <QCheckBox>
#include <QClipboard>
#include <QDialogButtonBox>
#include <QFileDialog>
#include <QFontDatabase>
#include <QFormLayout>
#include <QGroupBox>
#include <QLabel>
#include <QLineEdit>
#include <QMessageBox>
#include <QMimeData>
#include <QPushButton>
#include <QSpinBox>
#include <QStyle>

using namespace Qt::StringLiterals;
using namespace std::chrono_literals;

namespace
{
QLabel *createValueLabel()
{
    auto *label = new QLabel;
    label->setTextFormat(Qt::PlainText);
    label->setWordWrap(true);
    QSizePolicy policy = label->sizePolicy(); // keeps the height-for-width flag
    policy.setHorizontalPolicy(QSizePolicy::Expanding);
    label->setSizePolicy(policy);
    label->setTextInteractionFlags(Qt::TextSelectableByMouse);
    return label;
}

QHBoxLayout *createRow(QWidget *value, QWidget *button)
{
    auto *row = new QHBoxLayout;
    row->addWidget(value, 1);
    row->addWidget(button, 0, Qt::AlignTop);
    return row;
}

// addRow() binds the label only when the field is a widget, not a layout.
void addRow(QFormLayout *form, const QString &text, QWidget *value, QWidget *button)
{
    auto *label = new QLabel(text);
    label->setBuddy(value);
    form->addRow(label, createRow(value, button));
}

QFormLayout *createForm(QWidget *parent)
{
    auto *form = new QFormLayout(parent);
    form->setFieldGrowthPolicy(QFormLayout::ExpandingFieldsGrow);
    return form;
}
}

SettingsWindow::SettingsWindow(AgentClient *client, ServiceControl *service, QWidget *parent)
    : QDialog(parent, Qt::Window)
    , m_client(client)
    , m_service(service)
{
    setWindowTitle(tr("Settings"));

    m_messageIcon = new QLabel;
    m_message = createValueLabel();
    m_messageArea = new QWidget;
    auto *messageRow = new QHBoxLayout(m_messageArea);
    messageRow->setContentsMargins({});
    messageRow->addWidget(m_messageIcon, 0, Qt::AlignTop);
    messageRow->addWidget(m_message, 1);

    auto *buttons = new QDialogButtonBox(QDialogButtonBox::Apply | QDialogButtonBox::Close);
    m_apply = buttons->button(QDialogButtonBox::Apply);
    connect(m_apply, &QPushButton::clicked, this, &SettingsWindow::applyChanges);
    m_close = buttons->button(QDialogButtonBox::Close);
    connect(buttons, &QDialogButtonBox::rejected, this, &QDialog::reject);

    auto *layout = new QVBoxLayout(this);
    layout->addWidget(createServiceSection());
    layout->addWidget(createHomeAssistantSection());
    layout->addWidget(createShutdownSection());
    layout->addWidget(createWakeOnLanSection());
    layout->addWidget(createHttpsSection());
    layout->addStretch();
    layout->addWidget(m_messageArea);
    layout->addWidget(buttons);
    m_apply->setDefault(true); // works only once the button is in the window

    m_clock.setInterval(1s);
    connect(&m_clock, &QTimer::timeout, this, &SettingsWindow::updateTimes);
    connect(client, &AgentClient::changed, this, &SettingsWindow::updateState);
    connect(service, &ServiceControl::changed, this, &SettingsWindow::updateState);

    clearMessage();
    updateState();
    resize(600, sizeHint().height());
}

QWidget *SettingsWindow::createServiceSection()
{
    auto *section = new QGroupBox(tr("Service"));
    m_serviceState = createValueLabel();
    m_serviceButton = new QPushButton;
    connect(m_serviceButton, &QPushButton::clicked, this, &SettingsWindow::changeService);
    addRow(createForm(section), tr("State:"), m_serviceState, m_serviceButton);
    return section;
}

QWidget *SettingsWindow::createHomeAssistantSection()
{
    auto *section = new QGroupBox(tr("Home Assistant"));
    m_lastContact = createValueLabel();
    m_port = createValueLabel();
    m_tokenState = createValueLabel();
    m_newToken = new QPushButton(tr("&New token…"));
    connect(m_newToken, &QPushButton::clicked, this, &SettingsWindow::createToken);
    auto *form = createForm(section);
    form->addRow(tr("Last contact:"), m_lastContact);
    form->addRow(tr("Network port:"), m_port);
    addRow(form, tr("Token:"), m_tokenState, m_newToken);
    return section;
}

QWidget *SettingsWindow::createShutdownSection()
{
    auto *section = new QGroupBox(tr("Shutdown"));
    m_pending = createValueLabel();
    m_cancel = new QPushButton(tr("&Cancel shutdown"));
    connect(m_cancel, &QPushButton::clicked, this, &SettingsWindow::cancelShutdown);
    m_delay = new QSpinBox;
    m_delay->setRange(5, 600);
    m_delay->setSuffix(tr(" s"));
    connect(m_delay, &QSpinBox::valueChanged, this, &SettingsWindow::updateButtons);
    auto *form = createForm(section);
    addRow(form, tr("Pending:"), m_pending, m_cancel);
    form->addRow(tr("&Delay:"), m_delay);
    return section;
}

QWidget *SettingsWindow::createWakeOnLanSection()
{
    auto *section = new QGroupBox(tr("Wake-on-LAN"));
    m_wakeOnLan = createValueLabel();
    m_wakeOnLan->setTextFormat(Qt::RichText);
    m_wakeOnLan->setTextInteractionFlags(Qt::TextBrowserInteraction);
    m_wakeOnLan->setOpenExternalLinks(true);
    m_interface = createValueLabel();
    m_mac = createValueLabel();
    m_copyMac = new QPushButton(tr("C&opy"));
    m_copyMac->setAccessibleName(tr("Copy the MAC address"));
    connect(m_copyMac, &QPushButton::clicked, this, [this] { QApplication::clipboard()->setText(m_mac->text()); });
    auto *form = createForm(section);
    form->addRow(tr("State:"), m_wakeOnLan);
    form->addRow(tr("Interface:"), m_interface);
    addRow(form, tr("MAC address:"), m_mac, m_copyMac);
    return section;
}

QWidget *SettingsWindow::createHttpsSection()
{
    auto *section = new QGroupBox(tr("HTTPS"));
    m_https = new QCheckBox(tr("&Use HTTPS for Home Assistant"));
    connect(m_https, &QCheckBox::toggled, this, &SettingsWindow::updateButtons);
    auto *form = createForm(section);
    form->addRow(m_https);

    const auto addFile = [this, form](const QString &label, const QString &title, QLineEdit *&path,
                                      QPushButton *&browse) {
        path = new QLineEdit;
        connect(path, &QLineEdit::textChanged, this, &SettingsWindow::updateButtons);
        browse = new QPushButton(tr("Browse…"));
        browse->setAccessibleName(title);
        connect(browse, &QPushButton::clicked, this, [this, title, field = path] {
            const QString file = QFileDialog::getOpenFileName(this, title, field->text(),
                                                              tr("PEM files (*.pem *.crt *.cer *.key);;All files (*)"));
            if (!file.isEmpty())
                field->setText(file);
        });
        addRow(form, label, path, browse);
    };
    addFile(tr("C&ertificate:"), tr("Choose the certificate file"), m_certificate, m_browseCertificate);
    addFile(tr("&Key:"), tr("Choose the key file"), m_key, m_browseKey);
    return section;
}

void SettingsWindow::present()
{
    show();
    raise();
    activateWindow();
}

void SettingsWindow::showEvent(QShowEvent *event)
{
    QDialog::showEvent(event);
    if (event->spontaneous())
        return;
    // Unsaved changes from the last time are dropped.
    fillFields(m_settings);
    if (!m_waiting)
        clearMessage();
    m_enableFocused = false;
    m_tokenFocused = false;
    m_close->setFocus(); // not on the first button, which disables the service
    m_wasConnected = false; // loads the settings again
    m_clock.start();
    updateState();
}

bool SettingsWindow::event(QEvent *event)
{
    const bool result = QDialog::event(event);
    // A window doesn't make room for wrapped text by itself.
    if (event->type() == QEvent::LayoutRequest)
        resize(width(), qMax(height(), layout()->totalHeightForWidth(width())));
    return result;
}

void SettingsWindow::updateState()
{
    if (!isVisible()) {
        m_clock.stop();
        return;
    }
    const bool connected = m_client->isConnected();
    if (connected && !m_wasConnected)
        loadSettings();
    m_wasConnected = connected;

    const ServiceView service = Texts::service(m_service->info(), connected);
    m_action = service.action;
    m_serviceState->setText(service.text);
    if (m_action == ServiceAction::Enable)
        m_serviceButton->setText(tr("Enable &service"));
    else if (m_action == ServiceAction::Disable)
        m_serviceButton->setText(tr("Disable &service"));
    else
        m_serviceButton->setText(tr("Restart &service"));
    m_serviceButton->setVisible(m_action != ServiceAction::None);

    const QJsonObject &status = m_client->status();
    const QJsonObject network = connected ? status[u"network"].toObject() : QJsonObject();
    const QString unavailable = tr("Unknown while the service isn't running");
    m_port->setText(connected ? Texts::networkPort(status) : unavailable);
    m_tokenState->setText(connected ? Texts::token(status) : unavailable);
    m_wakeOnLan->setText(connected ? Texts::wakeOnLan(status) : unavailable);
    m_interface->setText(network[u"interface"].toString(tr("–")));
    m_mac->setText(network[u"mac"].toString(tr("–")));

    updateTimes();
    updateButtons();
    focusNextStep();
}

void SettingsWindow::updateTimes()
{
    const bool connected = m_client->isConnected();
    const QDateTime now = QDateTime::currentDateTimeUtc();
    const QDateTime at = m_client->shutdownAt();
    const QString unavailable = tr("Unknown while the service isn't running");
    m_lastContact->setText(connected ? Texts::lastContact(m_client->status(), now) : unavailable);
    if (!connected)
        m_pending->setText(unavailable);
    else
        m_pending->setText(at.isValid() ? Texts::countdown(at, now) : tr("None"));
}

void SettingsWindow::updateButtons()
{
    const bool connected = m_client->isConnected();
    const bool editable = connected && !m_waiting && !m_settings.isEmpty();
    m_serviceButton->setEnabled(!m_waiting);
    m_newToken->setEnabled(connected && !m_waiting);
    m_cancel->setEnabled(connected && m_client->shutdownAt().isValid());
    m_copyMac->setEnabled(connected && m_client->status()[u"network"].isObject());
    m_delay->setEnabled(editable);
    m_https->setEnabled(editable);
    for (QWidget *widget : std::initializer_list<QWidget *>{m_certificate, m_browseCertificate, m_key, m_browseKey})
        widget->setEnabled(editable && m_https->isChecked());
    m_apply->setEnabled(editable && !changes().isEmpty());
}

void SettingsWindow::focusNextStep()
{
    if (m_waiting)
        return;
    if (m_action == ServiceAction::Enable && !m_enableFocused) {
        m_enableFocused = true;
        m_serviceButton->setFocus();
    } else if (m_client->isConnected() && !m_client->status()[u"token"][u"configured"].toBool() && !m_tokenFocused) {
        m_tokenFocused = true;
        m_newToken->setFocus();
        showMessage(MessageKind::Information, tr("Next step: create a token and enter it in Home Assistant."));
    }
}

void SettingsWindow::showMessage(MessageKind kind, const QString &text)
{
    const auto icon =
        kind == MessageKind::Information ? QStyle::SP_MessageBoxInformation : QStyle::SP_MessageBoxWarning;
    const int size = style()->pixelMetric(QStyle::PM_SmallIconSize);
    m_messageIcon->setPixmap(style()->standardIcon(icon).pixmap(size));
    m_message->setText(text);
    m_messageArea->show();
    QAccessibleAnnouncementEvent announcement(m_message, text);
    QAccessible::updateAccessibility(&announcement);
}

void SettingsWindow::clearMessage()
{
    m_messageArea->hide();
}

void SettingsWindow::startWaiting()
{
    m_waiting = true;
    m_focusBefore = focusWidget(); // disabling a widget takes the focus away
    updateButtons();
    showMessage(MessageKind::Information, tr("Waiting for authorization…"));
}

void SettingsWindow::finishWaiting()
{
    m_waiting = false;
    clearMessage();
    updateButtons();
    if (m_focusBefore)
        m_focusBefore->setFocus();
    updateState();
}

void SettingsWindow::changeService()
{
    const auto done = [this](const QDBusError &error) {
        finishWaiting();
        if (error.type() == QDBusError::AccessDenied
            || error.name() == u"org.freedesktop.DBus.Error.InteractiveAuthorizationRequired")
            showMessage(MessageKind::Information,
                        tr("The service wasn't changed: the authorization was cancelled or refused."));
        else if (error.isValid())
            showMessage(MessageKind::Warning, error.message());
    };
    const ServiceAction action = m_action;
    startWaiting();
    if (action == ServiceAction::Enable)
        m_service->enable(done);
    else if (action == ServiceAction::Disable)
        m_service->disable(done);
    else
        m_service->restart(done);
}

void SettingsWindow::cancelShutdown()
{
    m_client->cancelShutdown([this](const AgentClient::Reply &reply) {
        if (!reply.ok())
            showMessage(MessageKind::Warning, Texts::cancelFailed());
    });
}

void SettingsWindow::createToken()
{
    if (m_client->status()[u"token"][u"configured"].toBool()) {
        QMessageBox question(QMessageBox::Warning, tr("New token"), tr("Replace the current token?"),
                             QMessageBox::Cancel, this);
        question.setInformativeText(
            tr("The current token stops working immediately. Home Assistant can't reach this computer until you enter "
               "the new one there."));
        const auto *replace = question.addButton(tr("&Replace token"), QMessageBox::AcceptRole);
        question.setDefaultButton(QMessageBox::Cancel);
        question.exec();
        if (question.clickedButton() != replace)
            return;
    }
    startWaiting();
    m_client->createToken([this](const AgentClient::Reply &reply) {
        finishWaiting();
        if (reply.ok())
            showToken(reply.body[u"token"].toString());
        else
            showMessage(reply.status == 403 ? MessageKind::Information : MessageKind::Warning,
                        Texts::requestError(reply.status, reply.body));
    });
}

void SettingsWindow::showToken(const QString &token)
{
    auto *dialog = new QDialog(this);
    dialog->setAttribute(Qt::WA_DeleteOnClose);
    dialog->setWindowTitle(tr("New token"));

    auto *field = new QLineEdit(token);
    field->setReadOnly(true);
    field->setFont(QFontDatabase::systemFont(QFontDatabase::FixedFont));
    field->setMinimumWidth(field->fontMetrics().horizontalAdvance(token) + 24);
    field->setCursorPosition(0);
    auto *label = new QLabel(tr("&Token for Home Assistant:"));
    label->setBuddy(field);
    auto *copy = new QPushButton(tr("&Copy"));
    copy->setAccessibleName(tr("Copy the token"));
    connect(copy, &QPushButton::clicked, dialog, [token] {
        auto *clip = new QMimeData;
        clip->setText(token);
        // Keeps the token out of the clipboard history.
        clip->setData(u"x-kde-passwordManagerHint"_s, "secret");
        QApplication::clipboard()->setMimeData(clip);
    });
    auto *note = new QLabel(tr("Copy it now, it won't be shown again."));
    auto *buttons = new QDialogButtonBox(QDialogButtonBox::Close);
    connect(buttons, &QDialogButtonBox::rejected, dialog, &QDialog::reject);

    auto *layout = new QVBoxLayout(dialog);
    layout->addWidget(label);
    layout->addLayout(createRow(field, copy));
    layout->addWidget(note);
    layout->addWidget(buttons);

    // The window may have been closed while waiting for the authorization.
    if (!isVisible())
        present();
    copy->setFocus();
    dialog->open();
}

void SettingsWindow::loadSettings()
{
    m_client->loadSettings([this](const AgentClient::Reply &reply) {
        if (!reply.ok()) {
            showMessage(MessageKind::Warning, Texts::requestError(reply.status, reply.body));
            return;
        }
        // Don't overwrite what the user is editing, e.g. after a reconnect.
        if (changes().isEmpty())
            fillFields(reply.body);
        else
            m_settings = reply.body;
        updateButtons();
    });
}

void SettingsWindow::fillFields(const QJsonObject &settings)
{
    m_settings = settings;
    const QJsonValue https = settings[u"https"];
    m_delay->setValue(settings[u"shutdown_delay_seconds"].toInt());
    m_https->setChecked(https[u"enabled"].toBool());
    m_certificate->setText(https[u"cert_file"].toString());
    m_key->setText(https[u"key_file"].toString());
}

QJsonObject SettingsWindow::changes() const
{
    QJsonObject result;
    if (m_settings.isEmpty())
        return result;
    if (m_delay->value() != m_settings[u"shutdown_delay_seconds"].toInt())
        result[u"shutdown_delay_seconds"] = m_delay->value();
    const QJsonObject https{{u"enabled"_s, m_https->isChecked()},
                            {u"cert_file"_s, m_certificate->text()},
                            {u"key_file"_s, m_key->text()}};
    if (https != m_settings[u"https"].toObject())
        result[u"https"] = https;
    return result;
}

void SettingsWindow::applyChanges()
{
    const bool hadHttps = m_settings[u"https"][u"enabled"].toBool();
    startWaiting();
    m_client->changeSettings(changes(), [this, hadHttps](const AgentClient::Reply &reply) {
        if (reply.ok())
            fillFields(reply.body);
        finishWaiting();
        if (!reply.ok()) {
            showMessage(reply.status == 403 ? MessageKind::Information : MessageKind::Warning,
                        Texts::requestError(reply.status, reply.body));
            return;
        }
        const bool hasHttps = m_settings[u"https"][u"enabled"].toBool();
        if (hasHttps == hadHttps) {
            showMessage(MessageKind::Information, tr("Saved."));
            return;
        }
        showMessage(MessageKind::Information,
                    tr("Saved. Now change the address in Home Assistant too, it starts with %1 from now on.")
                        .arg(hasHttps ? u"https://"_s : u"http://"_s));
    });
}
