// Runs only inside a disposable iOS Simulator. All contacts are synthetic.
// No device account, address book, calendar database or trust store is touched.
import Foundation
import Contacts
import Security

enum Failure: Error { case transport, discovery, cards, events }

final class Loopback: NSObject, URLSessionTaskDelegate, @unchecked Sendable {
    let pin: Data
    init(_ pin: Data) { self.pin = pin }
    func urlSession(_ session: URLSession, task: URLSessionTask,
                    willPerformHTTPRedirection response: HTTPURLResponse,
                    newRequest request: URLRequest, completionHandler: @escaping (URLRequest?) -> Void) {
        completionHandler(nil)
    }
    func urlSession(_ session: URLSession, didReceive challenge: URLAuthenticationChallenge,
                    completionHandler: @escaping (URLSession.AuthChallengeDisposition, URLCredential?) -> Void) {
        let space = challenge.protectionSpace
        guard space.host == "127.0.0.1", space.authenticationMethod == NSURLAuthenticationMethodServerTrust,
              let trust = space.serverTrust, let certs = SecTrustCopyCertificateChain(trust) as? [SecCertificate],
              let leaf = certs.first, SecCertificateCopyData(leaf) as Data == pin,
              SecTrustSetAnchorCertificates(trust, [leaf] as CFArray) == errSecSuccess,
              SecTrustEvaluateWithError(trust, nil) else {
            completionHandler(.cancelAuthenticationChallenge, nil)
            return
        }
        completionHandler(.useCredential, URLCredential(trust: trust))
    }
}

final class Fields: NSObject, XMLParserDelegate {
    var text = ""
    var values: [String:[String]] = [:]
    func parser(_ parser: XMLParser, didStartElement name: String, namespaceURI: String?,
                qualifiedName: String?, attributes: [String:String]) { text = "" }
    func parser(_ parser: XMLParser, foundCharacters string: String) { text += string }
    func parser(_ parser: XMLParser, didEndElement name: String, namespaceURI: String?, qualifiedName: String?) {
        if !text.isEmpty { values[name, default: []].append(text) }
        text = ""
    }
}

@main struct Probe {
    static func main() async throws {
        let args = CommandLine.arguments
        guard args.count == 4, let url = URL(string: args[1]), url.scheme == "https", url.host == "127.0.0.1",
              let cert = Data(base64Encoded: args[3]) else { throw Failure.transport }
        let session = URLSession(configuration: .ephemeral, delegate: Loopback(cert), delegateQueue: nil)
        defer { session.invalidateAndCancel() }
        func read(_ path: String, _ method: String, _ body: String) async throws -> [String:[String]] {
            var request = URLRequest(url: url.appendingPathComponent("protonsync/"+path))
            request.httpMethod = method
            request.httpBody = Data(body.utf8)
            request.setValue(args[2], forHTTPHeaderField: "Authorization")
            request.setValue("application/xml", forHTTPHeaderField: "Content-Type")
            request.setValue(method == "PROPFIND" ? "1" : "0", forHTTPHeaderField: "Depth")
            let (data, response) = try await session.data(for: request)
            guard (response as? HTTPURLResponse)?.statusCode == 207 else { throw Failure.transport }
            let fields = Fields()
            let parser = XMLParser(data: data)
            parser.shouldProcessNamespaces = true
            parser.delegate = fields
            guard parser.parse(), !(fields.values["status"] ?? []).contains(where: { $0.contains("503") }) else {
                throw Failure.discovery
            }
            return fields.values
        }
        let home = try await read("", "PROPFIND", #"<propfind xmlns="DAV:"><prop><sync-token/><getetag/><S:getctag xmlns:S="http://calendarserver.org/ns/"/></prop></propfind>"#)
        guard home["sync-token"]?.count == 3, home["sync-token"] == home["getctag"] else { throw Failure.discovery }
        for (path, count) in [("default/",1),("calendar-2/",11)] {
            let cal = try await read(path, "REPORT", #"<C:calendar-query xmlns:C="urn:ietf:params:xml:ns:caldav" xmlns:D="DAV:"><D:prop><C:calendar-data/></D:prop><C:filter><C:comp-filter name="VCALENDAR"><C:comp-filter name="VEVENT"><C:time-range start="20261224T000000Z" end="20261225T000000Z"/></C:comp-filter></C:comp-filter></C:filter></C:calendar-query>"#)
            guard let events = cal["calendar-data"], events.count == count,
                  events.allSatisfy({ $0.contains("BEGIN:VEVENT") && $0.contains("END:VEVENT") }) else { throw Failure.events }
            print("iOS URLSession verified \(count) events on \(path)")
        }
        let book = try await read("contacts/", "REPORT", #"<A:addressbook-query xmlns:A="urn:ietf:params:xml:ns:carddav" xmlns:D="DAV:"><D:prop><A:address-data/></D:prop><A:filter/></A:addressbook-query>"#)
        guard let cards = book["address-data"], cards.count == 2978 else { throw Failure.cards }
        let contacts = try CNContactVCardSerialization.contacts(with: Data(cards.joined(separator:"\r\n").utf8))
        guard contacts.count == cards.count, contacts.allSatisfy({ $0.phoneNumbers.count == 1 }) else { throw Failure.cards }
        print("iOS Contacts parsed \(contacts.count) vCards including phone numbers")
    }
}
