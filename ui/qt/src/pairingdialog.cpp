#include "pairingdialog.h"

#include "messagearea.h"
#include "texts.h"

#include <QDialogButtonBox>
#include <QEvent>
#include <QLabel>
#include <QLineEdit>
#include <QPushButton>
#include <QResizeEvent>
#include <QVBoxLayout>

using namespace Qt::StringLiterals;

PairingDialog::PairingDialog(const QString &url, QWidget *parent)
    : QDialog(parent)
{
    setWindowTitle(tr("Pair with Home Assistant"));
    setMinimumWidth(480);

    auto *layout = new QVBoxLayout(this);
    const auto addField = [layout](const QString &text, const QString &example, const QString &hint) {
        auto *field = new QLineEdit;
        field->setPlaceholderText(example);
        field->setAccessibleDescription(hint);
        auto *note = createValueLabel();
        note->setText(hint);
        auto *label = new QLabel(text);
        label->setBuddy(field);
        layout->addWidget(label);
        layout->addWidget(field);
        layout->addWidget(note);
        layout->addSpacing(12);
        return field;
    };
    m_url = addField(tr("&Address:"), u"https://ha.example.com"_s,
                     tr("The address that opens Home Assistant in a browser, without the page after it."));
    m_code = addField(tr("Co&de:"), u"1234-5678"_s,
                      url.isEmpty()
                          ? tr("In Home Assistant, go to Settings > Devices & services > Add integration and choose HA "
                               "Computer Link. The code it shows works once, for 10 minutes.")
                          : tr("If this computer is still in Home Assistant, get the code there with Reconfigure > Pair "
                               "again or replace a system, otherwise with Add integration. It works once, for 10 "
                               "minutes."));
    m_url->setText(url);

    m_warning = new MessageArea;
    m_message = new MessageArea;
    // Not Cancel, because a request that is waiting for the authorization goes on.
    auto *buttons = new QDialogButtonBox(QDialogButtonBox::Close);
    m_pair = buttons->addButton(tr("&Pair"), QDialogButtonBox::AcceptRole);
    connect(buttons, &QDialogButtonBox::accepted, this, &PairingDialog::submit);
    connect(buttons, &QDialogButtonBox::rejected, this, &QDialog::reject);

    layout->addWidget(m_warning);
    layout->addWidget(m_message);
    layout->addStretch(1);
    layout->addWidget(buttons);
    m_pair->setDefault(true); // works only once the button is in the window

    connect(m_url, &QLineEdit::textChanged, this, &PairingDialog::updateWarning);
    connect(m_url, &QLineEdit::textChanged, this, &PairingDialog::updateButton);
    connect(m_code, &QLineEdit::textChanged, this, &PairingDialog::updateButton);
    updateWarning();
    updateButton();
    (url.isEmpty() ? m_url : m_code)->setFocus();
}

bool PairingDialog::event(QEvent *event)
{
    const bool result = QDialog::event(event);
    // Qt doesn't follow the height of wrapped text in a window.
    const bool isNewWidth =
        event->type() == QEvent::Resize && static_cast<QResizeEvent *>(event)->oldSize().width() != width();
    if (event->type() == QEvent::Show || event->type() == QEvent::LayoutRequest || isNewWidth)
        setMinimumHeight(layout()->totalHeightForWidth(width()));
    if (event->type() == QEvent::Show)
        resize(width(), minimumHeight());
    return result;
}

void PairingDialog::submit()
{
    setWaiting(true);
    m_message->showMessage(MessageArea::Information, Texts::waiting());
    Q_EMIT submitted(m_url->text().trimmed(), m_code->text().trimmed());
}

void PairingDialog::showError(const QString &code, const QString &text)
{
    setWaiting(false);
    static const QStringList wrongAddress{
        u"invalid_url"_s, u"cannot_resolve"_s, u"cannot_connect"_s, u"certificate_name"_s,
        u"not_https"_s, u"redirected"_s, u"integration_not_found"_s, u"unexpected_response"_s};
    if (wrongAddress.contains(code))
        m_url->setFocus();
    else if (code == u"invalid_code")
        m_code->selectAll();
    m_message->showMessage(MessageArea::Warning, text);
}

void PairingDialog::setWaiting(bool waiting)
{
    m_waiting = waiting;
    // Not disabled: the focus would move to Close, where another Enter would close the dialog.
    m_code->setFocus();
    m_url->setReadOnly(waiting);
    m_code->setReadOnly(waiting);
    updateButton();
}

void PairingDialog::updateWarning()
{
    const bool insecure = Texts::isUnencrypted(m_url->text());
    if (!insecure)
        m_warning->clear();
    else if (m_warning->text().isEmpty()) // announced only once
        m_warning->showMessage(MessageArea::Warning, Texts::unencrypted());
}

void PairingDialog::updateButton()
{
    m_pair->setEnabled(!m_waiting && !m_url->text().trimmed().isEmpty() && !m_code->text().trimmed().isEmpty());
}
